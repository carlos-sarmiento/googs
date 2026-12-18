package transferbinding

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"

	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

// PreparationSchema derives the advertised strict context schema from the
// consumer contract. It preserves every domain selector and required field.
func PreparationSchema(d registry.Descriptor) (json.RawMessage, error) {
	if !d.AcceptsUpload {
		return nil, errors.New("operation does not accept uploads")
	}
	var input map[string]any
	if err := json.Unmarshal(d.InputSchema, &input); err != nil {
		return nil, err
	}
	slots, err := Slots(d)
	if err != nil {
		return nil, err
	}
	if len(slots) == 0 && len(d.EmbeddedTransferRoles) == 0 {
		return nil, errors.New("operation has no upload slots")
	}
	var rewrite func(any)
	rewrite = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			if props, ok := value["properties"].(map[string]any); ok {
				for name, raw := range props {
					if uploadField(name) {
						if strings.HasSuffix(name, "_ids") {
							existing, _ := raw.(map[string]any)
							if ref, ok := existing["$ref"].(string); ok && strings.HasPrefix(ref, "#/$defs/") {
								defs, _ := input["$defs"].(map[string]any)
								target, _ := defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
								existing = map[string]any{}
								for key, value := range target {
									existing[key] = value
								}
							}
							if existing == nil {
								existing = map[string]any{}
							}
							delete(existing, "$ref")
							existing["type"] = "array"
							existing["items"] = map[string]any{"type": "null"}
							props[name] = existing
						} else {
							props[name] = map[string]any{"anyOf": []any{map[string]any{"type": "null"}, map[string]any{"type": "string", "const": ""}}}
						}
					}
				}
			}
			for _, raw := range value {
				rewrite(raw)
			}
		case []any:
			for _, raw := range value {
				rewrite(raw)
			}
		}
	}
	rewrite(input)
	defs, _ := input["$defs"].(map[string]any)
	delete(input, "$defs")
	delete(input, "$schema")
	// The shared transfer library refuses context schemas with references or
	// identifiers, so local definitions are inlined and the result is
	// self-contained.
	inlined, err := inlineDefinitions(input, defs, nil)
	if err != nil {
		return nil, fmt.Errorf("operation %s: %w", d.ID, err)
	}
	input = inlined.(map[string]any)
	patterns := []string{}
	for _, slot := range slots {
		patterns = append(patterns, strings.ReplaceAll(regexp.QuoteMeta(slot), `\*`, `(?:0|[1-9][0-9]*)`))
	}
	out := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"arguments", "slot"}, "properties": map[string]any{"arguments": input, "slot": map[string]any{"type": "string", "pattern": "^(?:" + strings.Join(patterns, "|") + ")$"}}}
	if len(d.EmbeddedTransferRoles) > 0 {
		rolePatterns := []string{}
		for _, role := range d.EmbeddedTransferRoles {
			rolePatterns = append(rolePatterns, regexp.QuoteMeta(role))
		}
		embeddedSlot := "^/embedded/(?:" + strings.Join(rolePatterns, "|") + ")/(?:0|[1-9][0-9]*)$"
		props := out["properties"].(map[string]any)
		directSlot := props["slot"]
		props["slot"] = map[string]any{"anyOf": []any{directSlot, map[string]any{"type": "string", "pattern": embeddedSlot}}}
		props["embedded"] = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"source_role", "ordinal", "normalized_source_sha256"}, "properties": map[string]any{
			"source_role":              map[string]any{"type": "string", "enum": d.EmbeddedTransferRoles},
			"ordinal":                  map[string]any{"type": "integer", "minimum": 0, "maximum": 9007199254740991},
			"normalized_source_sha256": map[string]any{"type": "string", "pattern": "^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$"},
		}}
		out["oneOf"] = []any{
			map[string]any{"not": map[string]any{"required": []string{"embedded"}}, "properties": map[string]any{"slot": directSlot}},
			map[string]any{"required": []string{"embedded"}, "properties": map[string]any{"slot": map[string]any{"type": "string", "pattern": embeddedSlot}}},
		}
	}
	return json.Marshal(out)
}

// scopeKeywords are the JSON Schema keywords that refer elsewhere or change
// resolution scope; none may remain in a context schema.
var scopeKeywords = []string{"$ref", "$dynamicRef", "$id", "$dynamicAnchor", "$anchor", "$recursiveRef", "$recursiveAnchor"}

// inlineDefinitions returns a copy of node with every local "#/$defs/<name>"
// reference replaced by its definition. A reference with sibling keywords
// keeps them and applies the definition through allOf, which is what $ref
// means beside other keywords in Draft 2020-12. Recursive definitions, other
// references and identifiers cannot be made self-contained and are errors.
func inlineDefinitions(node any, defs map[string]any, stack []string) (any, error) {
	switch value := node.(type) {
	case map[string]any:
		for _, keyword := range scopeKeywords[1:] {
			if _, found := value[keyword]; found {
				return nil, fmt.Errorf("schema keyword %s is not supported in a transfer context", keyword)
			}
		}
		out := make(map[string]any, len(value))
		for key, child := range value {
			if key == "$ref" {
				continue
			}
			copied, err := inlineDefinitions(child, defs, stack)
			if err != nil {
				return nil, err
			}
			out[key] = copied
		}
		raw, isRef := value["$ref"]
		if !isRef {
			return out, nil
		}
		ref, _ := raw.(string)
		name, local := strings.CutPrefix(ref, "#/$defs/")
		target, found := defs[name].(map[string]any)
		if !local || !found {
			return nil, fmt.Errorf("unresolvable schema reference %q", ref)
		}
		for _, seen := range stack {
			if seen == name {
				return nil, fmt.Errorf("recursive schema reference %q", ref)
			}
		}
		expanded, err := inlineDefinitions(target, defs, append(append([]string{}, stack...), name))
		if err != nil {
			return nil, err
		}
		if len(out) == 0 {
			return expanded, nil
		}
		all, _ := out["allOf"].([]any)
		out["allOf"] = append(append([]any{}, all...), expanded)
		return out, nil
	case []any:
		out := make([]any, len(value))
		for i, child := range value {
			copied, err := inlineDefinitions(child, defs, stack)
			if err != nil {
				return nil, err
			}
			out[i] = copied
		}
		return out, nil
	}
	return node, nil
}

// ValidatePreparationContext checks the same structural schema advertised to
// agents and requires slot to select an actual null placeholder. Domain semantic
// validation runs again at consumption with real handles via UploadContext.
func ValidatePreparationContext(d registry.Descriptor, raw json.RawMessage) error {
	var checked json.RawMessage
	if err := strictjson.Decode(raw, &checked); err != nil {
		return err
	}
	var context Context
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&context); err != nil {
		return err
	}
	schema, err := PreparationSchema(d)
	if err != nil {
		return err
	}
	var definition jsonschema.Schema
	if err = json.Unmarshal(schema, &definition); err != nil {
		return err
	}
	resolved, err := definition.Resolve(nil)
	if err != nil {
		return err
	}
	var instance any
	if err = json.Unmarshal(raw, &instance); err != nil {
		return err
	}
	if err = resolved.Validate(instance); err != nil {
		return err
	}
	account, ok := context.Arguments["account"].(string)
	if !ok || account == "" {
		return errors.New("context account required")
	}
	if context.Embedded != nil {
		embedded := context.Embedded
		if context.Slot != fmt.Sprintf("/embedded/%s/%d", embedded.SourceRole, embedded.Ordinal) || d.ValidateEmbeddedTransfer == nil {
			return errors.New("invalid embedded source slot")
		}
		arguments, err := json.Marshal(context.Arguments)
		if err != nil {
			return err
		}
		return d.ValidateEmbeddedTransfer(arguments, embedded.SourceRole)
	}
	var current any = context.Arguments
	for _, part := range strings.Split(strings.TrimPrefix(context.Slot, "/"), "/") {
		switch node := current.(type) {
		case map[string]any:
			var exists bool
			current, exists = node[part]
			if !exists {
				return errors.New("slot placeholder missing")
			}
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(node) || strconv.Itoa(index) != part {
				return errors.New("invalid slot index")
			}
			current = node[index]
		default:
			return errors.New("slot placeholder missing")
		}
	}
	if current != nil {
		return errors.New("slot must select a null transfer placeholder")
	}
	// Run native semantic validation with deterministic synthetic handles in
	// place of the not-yet-allocated references. This is schema validation only;
	// no synthetic handle is persisted, authorized or sent to a provider.
	var arguments map[string]any
	argumentsRaw, err := json.Marshal(context.Arguments)
	if err != nil {
		return err
	}
	copyDecoder := json.NewDecoder(bytes.NewReader(argumentsRaw))
	copyDecoder.UseNumber()
	if err := copyDecoder.Decode(&arguments); err != nil {
		return err
	}
	templates, err := Slots(d)
	if err != nil {
		return err
	}
	var fill func(any, []string, string)
	fill = func(node any, tokens []string, path string) {
		if len(tokens) == 0 {
			return
		}
		visit := func(value any, part string, set func(any)) {
			current := path + "/" + part
			if len(tokens) > 1 {
				fill(value, tokens[1:], current)
				return
			}
			if value == nil {
				set(uuid.NewSHA1(uuid.NameSpaceURL, []byte(d.ID+current)).String())
			}
		}
		if tokens[0] == "*" {
			if values, ok := node.([]any); ok {
				for index, value := range values {
					i := index
					visit(value, strconv.Itoa(i), func(v any) { values[i] = v })
				}
			}
			return
		}
		if values, ok := node.(map[string]any); ok {
			if value, exists := values[tokens[0]]; exists {
				visit(value, tokens[0], func(v any) { values[tokens[0]] = v })
			}
		}
	}
	for _, template := range templates {
		fill(arguments, strings.Split(strings.TrimPrefix(template, "/"), "/"), "")
	}
	synthetic, err := json.Marshal(arguments)
	if err != nil {
		return err
	}
	return d.Validate(synthetic)
}
