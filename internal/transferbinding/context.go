// Package transferbinding prepares complete domain bindings for the shared
// transfer migration. It does not activate or replace the serving transport.
package transferbinding

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

var (
	errNoUploads            = errors.New("operation does not accept uploads")
	errUploadContextAccount = errors.New("upload context requires account")
	errInvalidSlotTemplate  = errors.New("invalid slot template")
	errSlotNotUpload        = errors.New("slot must identify one nonempty schema-declared upload reference")
)

// wrap returns err wrapped with %w so its text and errors.Is/As identity are
// preserved; nil stays nil.
func wrap(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%w", err)
}

// marshal is json.Marshal with a %w-wrapped (text-identical) error.
func marshal(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, wrap(err)
	}

	return b, nil
}

type Context struct {
	Arguments map[string]any  `json:"arguments"`
	Slot      string          `json:"slot"`
	Embedded  *EmbeddedSource `json:"embedded,omitempty"`
}

func uploadField(name string) bool {
	return name == "upload_id" || name == "upload_ids" || strings.HasSuffix(name, "_upload_id") || strings.HasSuffix(name, "_upload_ids")
}

// Slots enumerates schema-declared input positions only. Wildcards are array
// markers; callers must bind a concrete canonical zero-based index at runtime.
func Slots(d registry.Descriptor) ([]string, error) {
	var root map[string]any
	if err := json.Unmarshal(d.InputSchema, &root); err != nil {
		return nil, wrap(err)
	}
	var walk func(map[string]any, string, map[string]bool) []string
	walk = func(node map[string]any, path string, stack map[string]bool) []string {
		if ref, ok := node["$ref"].(string); ok {
			if !strings.HasPrefix(ref, "#/$defs/") {
				return nil
			}

			if stack[ref] {
				return nil
			}

			next := map[string]bool{}
			for k, v := range stack {
				next[k] = v
			}
			next[ref] = true
			defs, _ := root["$defs"].(map[string]any)
			target, _ := defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)

			return walk(target, path, next)
		}
		var out []string

		props, _ := node["properties"].(map[string]any)
		for name, raw := range props {
			nested, _ := raw.(map[string]any)

			p := path + "/" + name
			if uploadField(name) {
				if strings.HasSuffix(name, "_ids") {
					p += "/*"
				}

				out = append(out, p)

				continue
			}

			out = append(out, walk(nested, p, stack)...)
		}

		if items, ok := node["items"].(map[string]any); ok {
			out = append(out, walk(items, path+"/*", stack)...)
		}

		for _, kind := range []string{"anyOf", "oneOf", "allOf"} {
			if branches, ok := node[kind].([]any); ok {
				for _, raw := range branches {
					nested, _ := raw.(map[string]any)
					out = append(out, walk(nested, path, stack)...)
				}
			}
		}

		return out
	}
	slots := walk(root, "", map[string]bool{})
	sort.Strings(slots)

	return slots, nil
}

// UploadContext validates the complete consumer input, then replaces only
// schema-declared transfer references with null placeholders. Array structure,
// account, request_id, destination IDs, revisions and every other domain value
// remain bound. slot identifies exactly one nonempty uploaded input position.
func UploadContext(d registry.Descriptor, input json.RawMessage, slot string) (json.RawMessage, error) {
	if !d.AcceptsUpload || d.Validate == nil {
		return nil, errNoUploads
	}

	if err := d.Validate(input); err != nil {
		return nil, wrap(err)
	}

	var checked json.RawMessage
	if err := strictjson.Decode(input, &checked); err != nil {
		return nil, wrap(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()

	var args map[string]any
	if err := decoder.Decode(&args); err != nil {
		return nil, wrap(err)
	}

	account, ok := args["account"].(string)
	if !ok || account == "" {
		return nil, errUploadContextAccount
	}

	templates, err := Slots(d)
	if err != nil {
		return nil, err
	}
	found := false
	var project func(any, []string, string) error

	project = func(node any, tokens []string, path string) error {
		if len(tokens) == 0 {
			return errInvalidSlotTemplate
		}
		token := tokens[0]
		replace := func(value any, current string, set func(any)) error {
			if len(tokens) > 1 {
				return project(value, tokens[1:], current)
			}

			id, ok := value.(string)
			if !ok || id == "" {
				return nil
			}

			if current == slot {
				found = true
			}

			set(nil)

			return nil
		}

		if token == "*" {
			values, ok := node.([]any)
			if !ok {
				return nil
			}

			for i, value := range values {
				index := i
				if replaceErr := replace(value, fmt.Sprintf("%s/%d", path, i), func(v any) { values[index] = v }); replaceErr != nil {
					return replaceErr
				}
			}

			return nil
		}

		object, ok := node.(map[string]any)
		if !ok {
			return nil
		}

		value, exists := object[token]
		if !exists {
			return nil
		}

		return replace(value, path+"/"+token, func(v any) { object[token] = v })
	}
	for _, template := range templates {
		if err := project(args, strings.Split(strings.TrimPrefix(template, "/"), "/"), ""); err != nil {
			return nil, err
		}
	}

	if !found {
		return nil, errSlotNotUpload
	}

	return marshal(Context{Arguments: args, Slot: slot})
}
