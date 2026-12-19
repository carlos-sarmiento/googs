// Package parity compares native descriptors against the captured source surface.
// A registered handler alone is deliberately insufficient for release qualification.
package parity

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/registry"
)

type Field struct {
	Name string `json:"name"`
}
type Operation struct {
	ID          string  `json:"operation_id"`
	Bridge      bool    `json:"bridge_catalog"`
	Positionals []Field `json:"positionals"`
	Flags       []Field `json:"flags"`
}
type Inventory struct {
	Count      int         `json:"source_path_count"`
	Operations []Operation `json:"operations"`
}

// FieldReview explicitly records renames, equivalent typed representations, or
// operator-only CLI flags. CLI syntax need not leak into the native API.
type FieldReview struct {
	Target    string `json:"target,omitempty"`
	Rationale string `json:"rationale"`
}
type Review struct {
	Disposition   string                 `json:"disposition,omitempty"`
	Rationale     string                 `json:"rationale,omitempty"`
	Fields        map[string]FieldReview `json:"fields"`
	WorkflowTests []string               `json:"workflow_tests"`
	PolicyTests   []string               `json:"policy_tests"`
}
type Row struct {
	ID     string   `json:"operation_id"`
	Bridge bool     `json:"bridge_catalog"`
	Native string   `json:"native_operation,omitempty"`
	State  string   `json:"state"`
	Gaps   []string `json:"gaps,omitempty"`
}
type Report struct {
	Total        int   `json:"total"`
	Registered   int   `json:"registered"`
	Qualified    int   `json:"qualified"`
	OperatorOnly int   `json:"operator_only"`
	OutOfScope   int   `json:"out_of_scope"`
	ReleaseReady bool  `json:"release_ready"`
	Operations   []Row `json:"operations"`
}

var (
	errInventoryCountMismatch   = errors.New("inventory count mismatch")
	errEmptySourceOperation     = errors.New("empty source operation")
	errDuplicateSourceOperation = errors.New("duplicate source operation")
	errUnknownSourceMapping     = errors.New("unknown source mapping")
	errAmbiguousSourceMapping   = errors.New("ambiguous source mapping")
	errInvalidDisposition       = errors.New("invalid disposition for")
	errUnjustifiedOperator      = errors.New("unjustified operator disposition for")
	errUnjustifiedNonGoogle     = errors.New("unjustified non-Google exclusion for")
	errUnknownReviewedOperation = errors.New("unknown reviewed operation")
	errExposedByNativeHandler   = errors.New("exposed by native handler")
)

// This closed list implements the plan's operator boundary. Business operations
// cannot be waived by adding a disposition to the evidence file.
var operatorOnly = map[string]bool{
	"drive.changes.serve":        true,
	"gmail.watch.serve":          true,
	"gmail.settings.watch.serve": true,
	"gmail.track.setup":          true,
	"gmail.track.key.rotate":     true,
}

func Analyze(inv Inventory, r *registry.Registry, reviews map[string]Review) (Report, error) {
	var report Report
	if inv.Count == 0 || inv.Count != len(inv.Operations) {
		return report, errInventoryCountMismatch
	}
	source := map[string]Operation{}

	for _, op := range inv.Operations {
		if op.ID == "" {
			return report, errEmptySourceOperation
		}

		if _, exists := source[op.ID]; exists {
			return report, fmt.Errorf("%w %s", errDuplicateSourceOperation, op.ID)
		}
		source[op.ID] = op
	}
	mapped := map[string]registry.Descriptor{}

	for _, d := range r.List() {
		for _, id := range d.Sources {
			if _, exists := source[id]; !exists {
				return report, fmt.Errorf("%w %s", errUnknownSourceMapping, id)
			}

			if _, exists := mapped[id]; exists {
				return report, fmt.Errorf("%w %s", errAmbiguousSourceMapping, id)
			}
			mapped[id] = d
		}
	}

	for id, review := range reviews {
		if review.Disposition != "" && review.Disposition != "supported" && review.Disposition != "operator_only" && review.Disposition != "out_of_scope_non_google" {
			return report, fmt.Errorf("%w %s", errInvalidDisposition, id)
		}

		if review.Disposition == "operator_only" && (!operatorOnly[id] || strings.TrimSpace(review.Rationale) == "" || !hasEvidence(review.PolicyTests)) {
			return report, fmt.Errorf("%w %s", errUnjustifiedOperator, id)
		}

		if review.Disposition == "out_of_scope_non_google" && ((id != "gmail.track.opens" && id != "gmail.track.status") || source[id].Bridge || strings.TrimSpace(review.Rationale) == "" || !hasEvidence(review.PolicyTests)) {
			return report, fmt.Errorf("%w %s", errUnjustifiedNonGoogle, id)
		}

		if _, exists := source[id]; !exists {
			return report, fmt.Errorf("%w %s", errUnknownReviewedOperation, id)
		}
	}

	for _, op := range inv.Operations {
		row := Row{ID: op.ID, Bridge: op.Bridge, State: "missing"}

		d, exists := mapped[op.ID]
		if review := reviews[op.ID]; review.Disposition == "operator_only" || review.Disposition == "out_of_scope_non_google" {
			if exists {
				return report, fmt.Errorf("excluded path %s %w", op.ID, errExposedByNativeHandler)
			}

			row.State = review.Disposition
			if review.Disposition == "operator_only" {
				report.OperatorOnly++
			} else {
				report.OutOfScope++
			}

			report.Operations = append(report.Operations, row)

			continue
		}

		if !exists {
			row.Gaps = []string{"native handler missing"}
		} else {
			report.Registered++
			row.Native, row.State = d.ID, "unqualified"

			review, reviewed := reviews[op.ID]
			if !reviewed {
				row.Gaps = append(row.Gaps, "field and workflow review missing")
			}

			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if err := json.Unmarshal(d.InputSchema, &schema); err != nil {
				return report, fmt.Errorf("invalid schema for %s: %w", d.ID, err)
			}
			expected := map[string]bool{}
			inspect := func(kind string, fields []Field) {
				for _, f := range fields {
					key := kind + ":" + f.Name
					expected[key] = true

					decision, ok := review.Fields[key]
					if !ok || strings.TrimSpace(decision.Rationale) == "" {
						row.Gaps = append(row.Gaps, "unreviewed "+key)
						continue
					}

					if decision.Target != "" {
						if _, ok := schema.Properties[decision.Target]; !ok {
							row.Gaps = append(row.Gaps, "unknown native field "+decision.Target+" for "+key)
						}
					}
				}
			}
			inspect("argument", op.Positionals)
			inspect("flag", op.Flags)

			for key := range review.Fields {
				if !expected[key] {
					row.Gaps = append(row.Gaps, "stale field review "+key)
				}
			}

			if !hasEvidence(review.WorkflowTests) {
				row.Gaps = append(row.Gaps, "workflow test evidence missing")
			}

			if !hasEvidence(review.PolicyTests) {
				row.Gaps = append(row.Gaps, "policy test evidence missing")
			}

			if len(row.Gaps) == 0 {
				row.State = "qualified"
				report.Qualified++
			}
		}

		sort.Strings(row.Gaps)
		report.Operations = append(report.Operations, row)
	}

	sort.Slice(report.Operations, func(i, j int) bool { return report.Operations[i].ID < report.Operations[j].ID })
	report.Total = len(report.Operations)
	report.ReleaseReady = report.Total == report.Qualified+report.OperatorOnly+report.OutOfScope

	return report, nil
}

func hasEvidence(paths []string) bool {
	if len(paths) == 0 {
		return false
	}

	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			return false
		}
	}

	return true
}
