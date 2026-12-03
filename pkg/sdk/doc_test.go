// Package sdk_test enforces the SDK's dependency contract.
//
// The claim in pkg/sdk/client.go's package comment - "It depends only on the standard
// library" - is load-bearing. If pkg/sdk ever imports gin, sqlite, or internal/api/v1,
// every consumer that only wanted a typed HTTP client inherits this service's entire
// dependency graph and build weight. Prose cannot prevent that; a test can.
package sdk_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// expectedSources is the package's complete set of non-test files.
//
// It is explicit rather than discovered-and-trusted: if a file is renamed or deleted the
// check fails loudly, and if a new non-test file appears the set no longer matches, so the
// import check cannot silently shrink to a subset. The package is deliberately a single
// file so that a file-at-a-time analyzer sees the same package a whole-module build does
// (see docs/development/analyzer-single-file-limitation.md).
var expectedSources = []string{"sdk.go"}

// modulePathFromGoMod reads the module path from the repository's go.mod.
//
// A package inside the module is not a standard-library import even when its first path
// element contains no dot, so the module path has to be known to be rejected explicitly.
func modulePathFromGoMod(t *testing.T) string {
	t.Helper()
	// A package test runs with its own directory as the working directory, so the
	// module root is two levels up from pkg/sdk.
	raw, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "module "); ok {
			module := strings.TrimSpace(after)
			if module == "" {
				t.Fatalf("go.mod has an empty module directive: %q", line)
			}
			return module
		}
	}
	t.Fatal("go.mod has no module directive")
	return ""
}

// isStdlib reports whether an import path is a standard-library package.
//
// The standard library has no dot in the first path element; every external module does.
// This module's own path has no dot either, so isModuleInternal is needed as well.
func isStdlib(importPath string) bool {
	first, _, _ := strings.Cut(importPath, "/")
	return !strings.Contains(first, ".")
}

// isModuleInternal reports whether an import path belongs to this module.
//
// It must be checked before isStdlib: "llm-catalog" has no dot, so the stdlib heuristic
// would wave through an import of this service's own gin-based internals.
func isModuleInternal(importPath, modulePath string) bool {
	return importPath == modulePath || strings.HasPrefix(importPath, modulePath+"/")
}

// TestSDKImportsOnlyTheStandardLibrary parses the import block of every non-test file in
// the package and fails on any import outside the standard library.
func TestSDKImportsOnlyTheStandardLibrary(t *testing.T) {
	modulePath := modulePathFromGoMod(t)

	fset := token.NewFileSet()
	var checked, imports int

	// Discover the package's real non-test files and require an exact match with the
	// declared set, so both a missing file and an unexpected new one fail.
	discovered, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list package sources: %v", err)
	}
	var actual []string
	for _, name := range discovered {
		if !strings.HasSuffix(name, "_test.go") {
			actual = append(actual, name)
		}
	}
	if strings.Join(actual, ",") != strings.Join(expectedSources, ",") {
		t.Fatalf("package sources changed: have %v, expected %v", actual, expectedSources)
	}

	for _, name := range expectedSources {
		if _, err := os.Stat(name); err != nil {
			t.Fatalf("expected source file %s: %v", name, err)
		}
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		checked++

		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote import %s: %v", name, spec.Path.Value, err)
			}
			imports++

			pos := fset.Position(spec.Pos())
			if isModuleInternal(importPath, modulePath) {
				t.Errorf("%s:%d imports %q: the SDK must not import this module's own packages "+
					"(it would drag internal/api/v1 and gin into every consumer)",
					pos.Filename, pos.Line, importPath)
				continue
			}
			if !isStdlib(importPath) {
				t.Errorf("%s:%d imports %q: the SDK may depend only on the standard library",
					pos.Filename, pos.Line, importPath)
			}
		}
	}

	// Guard against a vacuous pass: if the parse found nothing, the assertion proved nothing.
	if checked != len(expectedSources) {
		t.Fatalf("checked %d files, want %d", checked, len(expectedSources))
	}
	if imports == 0 {
		t.Fatal("no imports were found; the dependency check would have passed vacuously")
	}
}

// TestIsStdlibClassifierContract pins the classifier the dependency check relies on, so a
// bad heuristic cannot make that check pass silently.
//
// isStdlib answers one question only: "does this path look like a standard-library
// package?" Its dot rule deliberately does NOT know about this module, whose path
// (llm-catalog) contains no dot and would otherwise be mistaken for stdlib. That is
// exactly why TestSDKImportsOnlyTheStandardLibrary rejects the module path explicitly
// before consulting isStdlib, and why the module-internal cases below are asserted to
// return true: the gap is the reason the second check exists.
func TestIsStdlibClassifierContract(t *testing.T) {
	stdlib := []string{
		"context", "net/http", "net/http/httptest", "encoding/json", "go/parser", "time",
	}
	for _, p := range stdlib {
		if !isStdlib(p) {
			t.Errorf("isStdlib(%q) = false, want true", p)
		}
	}

	// Anything with a dot in its first element is an external module path.
	external := []string{
		"github.com/gin-gonic/gin",
		"gopkg.in/yaml.v3",
		"modernc.org/sqlite",
	}
	for _, p := range external {
		if isStdlib(p) {
			t.Errorf("isStdlib(%q) = true, want false", p)
		}
	}

	// Documented gap: this module's own path has no dot, so isStdlib cannot reject it.
	// isModuleInternal covers those paths, and is pinned below.
	moduleInternal := []string{
		"llm-catalog/internal/api/v1",
		"llm-catalog/pkg/provider",
	}
	for _, p := range moduleInternal {
		if !isStdlib(p) {
			t.Errorf("isStdlib(%q) = false: the dot rule cannot classify this module's own "+
				"paths; isModuleInternal must", p)
		}
	}
}

// TestIsModuleInternal pins the check that closes the gap above.
func TestIsModuleInternal(t *testing.T) {
	const modulePath = "llm-catalog"

	internal := []string{
		"llm-catalog",
		"llm-catalog/internal/api/v1",
		"llm-catalog/pkg/provider",
		"llm-catalog/pkg/sdk",
	}
	for _, p := range internal {
		if !isModuleInternal(p, modulePath) {
			t.Errorf("isModuleInternal(%q, %q) = false, want true", p, modulePath)
		}
	}

	// Near-misses must not be mistaken for this module: a sibling module whose path
	// merely starts with the same letters is a different module.
	notInternal := []string{
		"context",
		"net/http",
		"github.com/gin-gonic/gin",
		"llm-catalog-extra/pkg/sdk",
		"llm-catalogx",
	}
	for _, p := range notInternal {
		if isModuleInternal(p, modulePath) {
			t.Errorf("isModuleInternal(%q, %q) = true, want false", p, modulePath)
		}
	}
}
