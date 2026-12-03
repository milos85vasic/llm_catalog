// Package architecture holds tests about the shape of the codebase rather than its
// behaviour.
//
// These tests exist because "callers never depend on a concrete provider" is a property
// that decays silently: one convenient import in a handler is enough to make the
// abstraction decorative, and nothing else would fail. A test is the only thing that keeps
// it true.
package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// modulePathFromGoMod reads the module path so internal imports can be recognised without
// guessing.
func modulePathFromGoMod(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if after, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(after)
		}
	}
	t.Fatal("go.mod has no module directive")
	return ""
}

// goFiles walks the repository and returns every non-test Go file, as a path relative to
// the repository root.
func goFiles(t *testing.T) []string {
	t.Helper()
	var out []string

	err := filepath.Walk(filepath.Join("..", ".."), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			switch info.Name() {
			case ".git", "submodules", "node_modules", "vendor", "specs", ".specify", ".claude":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		out = append(out, path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk repository: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("found no Go files; the walk is broken, not the architecture")
	}
	return out
}

// TestCallersDoNotImportConcreteProviders enforces SC-002.
//
// internal/providers is the concrete implementation layer: it knows about TMDB, OMDB and
// the rest. Only the composition root may import it. Everything else must go through
// pkg/provider contracts, so that swapping or removing an implementation cannot ripple
// into callers.
func TestCallersDoNotImportConcreteProviders(t *testing.T) {
	module := modulePathFromGoMod(t)
	concrete := module + "/internal/providers"

	// The composition root and the implementation package itself are the only places
	// allowed to name concrete providers.
	allowed := []string{
		filepath.Join("internal", "providerruntime"),
		filepath.Join("internal", "providers"),
		filepath.Join("cmd"),
	}

	fset := token.NewFileSet()
	var inspected int

	for _, path := range goFiles(t) {
		rel, err := filepath.Rel(filepath.Join("..", ".."), path)
		if err != nil {
			t.Fatalf("rel %s: %v", path, err)
		}
		rel = filepath.Clean(rel)

		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		inspected++

		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil || importPath != concrete {
				continue
			}
			if isAllowed(rel, allowed) {
				continue
			}
			pos := fset.Position(spec.Pos())
			t.Errorf("%s imports the concrete provider package %q.\n"+
				"  Callers must depend on pkg/provider contracts instead: ask the registry for a\n"+
				"  capability, never a vendor. If this file is genuinely part of the composition\n"+
				"  root, add it to the allow list in this test deliberately.", rel, importPath)
			_ = pos
		}
	}

	if inspected < 20 {
		t.Fatalf("only inspected %d files; the architecture guard would pass vacuously", inspected)
	}
}

func isAllowed(rel string, allowed []string) bool {
	for _, prefix := range allowed {
		if rel == prefix || strings.HasPrefix(rel, prefix+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// vendorConstructors are the functions that instantiate a vendor client directly.
//
// The rule is narrower than "never import internal/metadata", because that package also
// holds the Enricher orchestrator, which callers legitimately use. The decay this guards
// against is a caller bypassing the contracts and building a TMDB client of its own.
var vendorConstructors = map[string]bool{
	"NewTMDBClient":      true,
	"NewOMDBClient":      true,
	"NewTraktClient":     true,
	"NewWatchmodeClient": true,
	"NewSimklClient":     true,
	"NewFanartClient":    true,
}

// TestCallersDoNotConstructVendorClients enforces the other half of the rule: enrichment
// code must reach a vendor through a provider, not by constructing its client.
//
// Only the implementation layer and the composition root may construct clients directly.
func TestCallersDoNotConstructVendorClients(t *testing.T) {
	// cmd/ is a composition root: dependency injection has to construct implementations
	// somewhere, and main packages are where that belongs. What must not happen is a
	// library or domain package constructing a client behind the registry's back.
	//
	// Construction in cmd/ is still safe for enable/disable, because the enricher it feeds
	// is gated by providerruntime.EnabledFunc(registry): the clients exist, but a disabled
	// provider's client is never called. That wiring is asserted in
	// internal/metadata/enrichment_gate_test.go.
	allowed := []string{
		filepath.Join("internal", "providers"),
		filepath.Join("internal", "metadata"),
		filepath.Join("cmd"),
	}

	fset := token.NewFileSet()
	var inspected int

	for _, path := range goFiles(t) {
		rel, err := filepath.Rel(filepath.Join("..", ".."), path)
		if err != nil {
			t.Fatalf("rel %s: %v", path, err)
		}
		rel = filepath.Clean(rel)
		if isAllowed(rel, allowed) {
			continue
		}

		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		inspected++

		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "metadata" {
				return true
			}
			if !vendorConstructors[sel.Sel.Name] {
				return true
			}
			t.Errorf("%s calls metadata.%s directly.\n"+
				"  Constructing a vendor client outside internal/providers bypasses the registry,\n"+
				"  so enable/disable, priority and health reporting all stop applying to it.",
				rel, sel.Sel.Name)
			return true
		})
	}

	if inspected < 10 {
		t.Fatalf("only inspected %d files; the guard would pass vacuously", inspected)
	}
}
