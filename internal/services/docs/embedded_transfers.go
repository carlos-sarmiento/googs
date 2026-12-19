package docs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsmarkdown"
	"github.com/carlos-sarmiento/googs/internal/docssed"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
	"github.com/carlos-sarmiento/googs/internal/transferbinding"
)

var (
	errEmptyEmbeddedUpload             = errors.New("empty embedded upload")
	errImageParserSourceMismatch       = errors.New("image parser source mismatch")
	errUnsupportedEmbeddedSourceRole   = errors.New("unsupported embedded source role")
	errEmbeddedSourceTextOmitted       = errors.New("embedded source text must be omitted")
	errEmbeddedScriptOmitted           = errors.New("embedded script must be omitted")
	errEmbeddedSourceUploadPlaceholder = errors.New("embedded source upload must be a null placeholder")
	errEmbeddedImageNeedsMarkdown      = errors.New("embedded image source requires markdown")
	errEmbeddedSourceInvalid           = errors.New("source must be UTF-8 and at most 16 MiB")
	errArgumentsMissingSourceField     = errors.New("arguments must retain text or upload_id source field")
	errInlineSedMissingExpression      = errors.New("inline sed arguments must retain expression field")
	errNoEmbeddedSourceParser          = errors.New("operation has no embedded source parser")
	errOperationNotRegistered          = errors.New("operation not registered")
)

func bindEmbedded(a core.Access, role string, normalized []byte, ids []string) (core.Access, error) {
	if len(ids) == 0 || a.TransferOperation == "" {
		return a, nil
	} // Legacy transport retains its existing semantics.

	bindings, err := transferbinding.EmbeddedContexts(a.TransferArguments, role, normalized, ids)
	if err != nil {
		return a, wrapErr(err)
	}

	copied := map[string]json.RawMessage{}
	for id, value := range a.TransferEmbedded {
		copied[id] = value
	}

	for id, value := range bindings {
		copied[id] = value
	}
	a.TransferEmbedded = copied

	return a, nil
}

func bindRichEmbedded(a core.Access, p richPlan) (core.Access, error) {
	return bindEmbedded(a, "markdown", []byte(p.normalizedSource), p.uploadIDs)
}

// normalizedSed uses the actual enriched expression AST, including composite
// precedence. Only replacement image syntax is a dependency, never a pattern,
// ordinary text, table cell, footnote, or formatting literal containing upload:.
func normalizedSed(expressions []docssed.Expression) ([]byte, []string, error) {
	clonedRaw, err := json.Marshal(expressions)
	if err != nil {
		return nil, nil, wrapErr(err)
	}

	var normalized []docssed.Expression
	if err = json.Unmarshal(clonedRaw, &normalized); err != nil {
		return nil, nil, wrapErr(err)
	}
	ids := []string{}
	ordinals := map[string]int{}

	for i := range normalized {
		exp := &normalized[i]
		if exp.Cell != nil || (exp.Table != nil && !exp.Table.IsCreate) || (exp.Address != nil && exp.Command != docssed.CommandSubstitute) || exp.Command == docssed.CommandDelete || exp.Command == docssed.CommandTransliterate {
			continue
		}

		table := exp.TableCreate
		if table == nil {
			table = docssed.ParseTableCreate(exp.Replacement)
		}

		if table == nil {
			table = docssed.ParsePipeTable(exp.Replacement)
		}

		if table != nil {
			continue
		}
		spec := docssed.ParseImageSyntax(exp.Replacement)

		ref := exp.Image
		if ref == nil {
			ref = docssed.ParseImageReference(exp.Pattern)
		}
		short := false

		if spec == nil && ref != nil && strings.HasPrefix(exp.Replacement, "!(") && strings.HasSuffix(exp.Replacement, ")") {
			spec = &docssed.ImageSpec{URL: exp.Replacement[2 : len(exp.Replacement)-1]}
			short = true
		}

		if spec == nil || !strings.HasPrefix(spec.URL, "upload:") {
			continue
		}

		id := strings.TrimPrefix(spec.URL, "upload:")
		if id == "" {
			return nil, nil, errEmptyEmbeddedUpload
		}

		ordinal, ok := ordinals[id]
		if !ok {
			ordinal = len(ids)
			ordinals[id] = ordinal
			ids = append(ids, id)
		}

		start := 2
		if !short {
			start = strings.Index(exp.Replacement, "](") + 2

			offset := strings.Index(exp.Replacement[start:], spec.URL)
			if offset < 0 {
				return nil, nil, errImageParserSourceMismatch
			}
			start += offset
		}
		symbol := fmt.Sprintf("upload:slot:%d", ordinal)
		end := start + len(spec.URL)
		delta := len(symbol) - len(spec.URL)

		for _, span := range exp.BraceSpans {
			if span != nil {
				if span.Start >= end {
					span.Start += delta
				}

				if span.End >= end {
					span.End += delta
				}
			}
		}
		exp.Replacement = exp.Replacement[:start] + symbol + exp.Replacement[end:]
	}
	raw, err := json.Marshal(normalized)

	return raw, ids, wrapErr(err)
}

// embeddedDescriptor adds only source roles that this service actually parses.
func embeddedDescriptor(d registry.Descriptor) registry.Descriptor {
	role := ""

	switch d.ID {
	case "docs.write", "docs.update", "docs.create":
		role = "markdown"
	case "docs.sed":
		role = "sed"
	}

	if role == "" {
		return d
	}
	d.EmbeddedTransferRoles = []string{role}
	d.ValidateEmbeddedTransfer = func(raw json.RawMessage, sourceRole string) error {
		if sourceRole != role {
			return errUnsupportedEmbeddedSourceRole
		}
		var args map[string]any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()

		if err := decoder.Decode(&args); err != nil {
			return wrapErr(err)
		}

		for _, field := range []string{"text", "expression"} {
			if value, ok := args[field]; ok && value != "" {
				return errEmbeddedSourceTextOmitted
			}
		}

		if values, ok := args["expressions"].([]any); ok {
			for _, value := range values {
				if value != "" {
					return errEmbeddedScriptOmitted
				}
			}
		}

		if value, ok := args["upload_id"]; ok && value != nil && value != "" {
			return errEmbeddedSourceUploadPlaceholder
		}

		if value, ok := args["upload_id"]; ok && value == nil {
			args["upload_id"] = "00000000-0000-4000-8000-000000000001"
		}

		if role == "markdown" && d.ID != "docs.create" {
			if args["markdown"] != true {
				return errEmbeddedImageNeedsMarkdown
			}
			args["text"] = "validation source"
			delete(args, "upload_id")
		}

		if role == "sed" {
			args["expression"] = "s/x/y/"
			delete(args, "expressions")
			delete(args, "upload_id")
		}

		native, err := json.Marshal(args)
		if err != nil {
			return wrapErr(err)
		}

		switch d.ID {
		case "docs.write":
			var in WriteToolInput
			if err = registry.DecodeProviderJSON(native, &in); err == nil {
				err = in.Validate()
			}
		case "docs.update":
			var in UpdateInput
			if err = registry.DecodeProviderJSON(native, &in); err == nil {
				err = in.Validate()
			}
		case "docs.create":
			var in CreateInput
			if err = registry.DecodeProviderJSON(native, &in); err == nil {
				err = in.Validate()
			}
		case "docs.sed":
			var in SedInput
			if err = registry.DecodeProviderJSON(native, &in); err == nil {
				err = in.Validate()
			}
		}

		return err
	}

	return d
}

// EmbeddedUploadContexts computes metadata locally from source bytes with the
// same parsers used for execution. Source may contain upload:slot:N symbols
// before IDs are allocated. Returned keys identify those source dependencies;
// returned values contain no source body. No Google credentials or provider
// connection is needed. arguments must retain the final input field shape.
func EmbeddedUploadContexts(operation string, arguments json.RawMessage, source []byte) (map[string]json.RawMessage, error) {
	if len(source) > 16<<20 || !utf8.Valid(source) {
		return nil, errEmbeddedSourceInvalid
	}

	var fields map[string]json.RawMessage
	if err := strictjson.Decode(arguments, &fields); err != nil {
		return nil, wrapErr(err)
	}
	var normalized []byte
	var ids []string

	switch operation {
	case "docs.write", "docs.update", "docs.create":
		if operation != "docs.create" {
			if _, inline := fields["text"]; !inline {
				if _, staged := fields["upload_id"]; !staged {
					return nil, errArgumentsMissingSourceField
				}
			}
		}

		text := string(source)
		if operation == "docs.update" {
			text = docsmarkdown.StripHeadingAnchors(text)
		}

		plan, err := prepareRich(text)
		if err != nil {
			return nil, err
		}
		normalized = []byte(plan.normalizedSource)
		ids = plan.uploadIDs
	case "docs.sed":
		var in SedInput
		if err := registry.DecodeProviderJSON(arguments, &in); err != nil {
			return nil, wrapErr(err)
		}

		if in.UploadID != "" {
			for _, line := range strings.Split(string(source), "\n") {
				line = strings.TrimSpace(line)
				if line != "" && !strings.HasPrefix(line, "#") {
					in.Expressions = append(in.Expressions, line)
				}
			}
			in.UploadID = ""
		} else if len(in.Expressions) == 0 {
			if _, ok := fields["expression"]; !ok {
				return nil, errInlineSedMissingExpression
			}
			in.Expression = string(source)
		}

		expressions, err := in.parsed()
		if err != nil {
			return nil, err
		}

		normalized, ids, err = normalizedSed(expressions)
		if err != nil {
			return nil, err
		}
	default:
		return nil, errNoEmbeddedSourceParser
	}

	role := "markdown"
	if operation == "docs.sed" {
		role = "sed"
	}

	bindings, err := transferbinding.EmbeddedContexts(arguments, role, normalized, ids)
	if err != nil {
		return nil, wrapErr(err)
	}

	catalog := registry.New()
	if err := (&Service{}).Register(catalog); err != nil {
		return nil, err
	}

	descriptor, ok := catalog.Operation(operation)
	if !ok {
		return nil, errOperationNotRegistered
	}

	for _, binding := range bindings {
		if err := transferbinding.ValidatePreparationContext(descriptor, binding); err != nil {
			return nil, wrapErr(err)
		}
	}

	return bindings, nil
}
