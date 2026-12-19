package parity

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
)

var (
	errInvalidEvidence         = errors.New("invalid test evidence")
	errEvidenceNotNonemptyTest = errors.New("does not name a nonempty test")
)

// ValidateEvidence resolves repository-relative file#TestName references. CI must
// also execute these tests; existence alone cannot prove that assertions suffice.
func ValidateEvidence(root string, reviews map[string]Review) error {
	for id, review := range reviews {
		refs := append(append([]string{}, review.WorkflowTests...), review.PolicyTests...)
		for _, ref := range refs {
			path, name, ok := strings.Cut(ref, "#")
			if !ok || !filepath.IsLocal(path) || !strings.HasSuffix(path, "_test.go") || !strings.HasPrefix(name, "Test") || len(name) <= 4 {
				return fmt.Errorf("%s: %w %q (expected relative_test.go#TestName)", id, errInvalidEvidence, ref)
			}

			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, path), nil, 0)
			if err != nil {
				return fmt.Errorf("%s: cannot read test evidence %q: %w", id, ref, err)
			}
			found := false

			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if ok && fn.Recv == nil && fn.Name.Name == name && fn.Body != nil && len(fn.Body.List) > 0 {
					found = true
				}
			}

			if !found {
				return fmt.Errorf("%s: test evidence %q %w", id, ref, errEvidenceNotNonemptyTest)
			}
		}
	}

	return nil
}
