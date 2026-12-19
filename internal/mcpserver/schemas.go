package mcpserver

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func toolSchemas(d registry.Descriptor, accounts map[string]core.Account, operations []registry.Descriptor, product string) (json.RawMessage, json.RawMessage, error) {
	var input, output map[string]any
	if err := json.Unmarshal(d.InputSchema, &input); err != nil {
		return nil, nil, fmt.Errorf("%w", err)
	}

	if err := json.Unmarshal(d.OutputSchema, &output); err != nil {
		return nil, nil, fmt.Errorf("%w", err)
	}

	if props, ok := input["properties"].(map[string]any); ok {
		if d.ID == "files.prepare_upload" {
			if operation, ok := props["operation"].(map[string]any); ok {
				ids := make([]string, 0)
				consumers := make([]string, 0)

				for _, candidate := range operations {
					if !candidate.AcceptsUpload || product != "" && candidate.Product != product {
						continue
					}
					ids = append(ids, candidate.ID)
					consumers = append(consumers, candidate.ID+" -> "+candidate.Name)
				}

				sort.Strings(ids)
				sort.Strings(consumers)

				if len(ids) > 0 {
					operation["enum"] = ids
				} else {
					// A product may have no upload consumers. Keep the schema
					// valid while disallowing every operation value.
					operation["not"] = map[string]any{}
				}
				operation["description"] = "Upload operation ID (not a tool name). The returned transfer is bound to this operation; after uploading and completing it over HTTP, pass its ID in the upload field specified by the matching consumer tool schema. Consumers: " + strings.Join(consumers, "; ") + "."
			}
		}

		if account, ok := props["account"].(map[string]any); ok {
			aliases := make([]string, 0, len(accounts))
			for alias := range accounts {
				aliases = append(aliases, alias)
			}

			sort.Strings(aliases)
			account["enum"] = aliases
		}
	}

	transfer, err := jsonschema.For[struct {
		Transfer transfers.Metadata `json:"result_transfer"`
	}](nil)
	if err != nil {
		return nil, nil, err
	}
	// References generated for the native payload remain rooted in these defs.
	defs := output["$defs"]
	delete(output, "$defs")
	delete(output, "$schema")

	combined := map[string]any{"type": "object", "anyOf": []any{output, transfer}}
	if defs != nil {
		combined["$defs"] = defs
	}

	in, err := json.Marshal(input)
	if err != nil {
		return nil, nil, fmt.Errorf("%w", err)
	}

	out, err := json.Marshal(combined)
	if err != nil {
		return in, out, fmt.Errorf("%w", err)
	}

	return in, out, nil
}
