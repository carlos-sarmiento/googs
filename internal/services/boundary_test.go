package services

import (
	"go/build"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeServerDependencyBoundary(t *testing.T) {
	const module = "github.com/carlos-sarmiento/googs/"
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	visited := map[string]bool{}
	var visit func(string)
	visit = func(path string) {
		if visited[path] {
			return
		}
		visited[path] = true
		if path == "internal/cmd" || strings.HasPrefix(path, "internal/cmd/") || path == "internal/transferclient" {
			t.Errorf("native server depends on operator CLI/companion package %s", path)
			return
		}
		pkg, err := build.ImportDir(filepath.Join(root, path), 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, dependency := range pkg.Imports {
			if dependency == "os/exec" && (strings.HasPrefix(path, "internal/services") || path == "internal/mcpserver" || path == "internal/accounts" || path == "internal/nebartva" || path == "internal/transfers") {
				t.Errorf("native request implementation %s imports a process launcher", path)
			}
			// Retained OS credential backends may invoke native keychain utilities;
			// no server package may import the gog CLI or the signing companion.
			if strings.HasPrefix(dependency, module) {
				visit(strings.TrimPrefix(dependency, module))
			}
		}
	}
	visit("internal/services")
	visit("internal/mcpserver")
}
