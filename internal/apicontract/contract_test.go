package apicontract_test

// These tests are the executable form of the contract's promise: the OpenAPI document in api/
// describes exactly the routes the router registers, and the hand-written Go SDK calls only
// paths the document declares.
//
// They are static on purpose. No server, no database, no network: the check has to be cheap
// enough to run on every change and deterministic enough that a red result always means a real
// disagreement. What they cannot prove is that a response body still matches its schema — that
// needs a live service and is a separate check.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"llm-catalog/internal/apicontract"
)

const (
	// contractFile is the published contract, relative to this package.
	contractFile = "../../api/openapi.yaml"
	// routerFile is the only file that registers HTTP routes for the service.
	routerFile = "../../cmd/api-gin/main.go"
	// sdkDir is the hand-written client whose paths must exist in the contract.
	sdkDir = "../../pkg/sdk"
)

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	src, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return src
}

func loadContract(t *testing.T) *apicontract.Contract {
	t.Helper()
	contract, err := apicontract.LoadContractFile(contractFile)
	if err != nil {
		t.Fatalf("the contract does not parse, so nothing can be verified against it: %v", err)
	}
	return contract
}

func loadRouterRoutes(t *testing.T) []apicontract.Route {
	t.Helper()
	routes, err := apicontract.ParseRouterSource(readFile(t, routerFile))
	if err != nil {
		t.Fatalf("could not extract the router's routes: %v", err)
	}
	return routes
}

func describe(drift []apicontract.Drift) string {
	if len(drift) == 0 {
		return "(none)"
	}
	var builder strings.Builder
	for _, difference := range drift {
		builder.WriteString("\n  - ")
		builder.WriteString(difference.String())
	}
	return builder.String()
}

// TestContractDeclaresAnOperationForEveryPath proves the document is usable before anything is
// compared against it: a path with no operation is invisible to a client generator, and a
// misspelt operation ("movi:" for "get:") would otherwise be silently ignored.
func TestContractDeclaresAnOperationForEveryPath(t *testing.T) {
	contract := loadContract(t)

	if problems := contract.Problems; len(problems) > 0 {
		t.Fatalf("the contract has structural defects: %s", strings.Join(problems, "; "))
	}
	if !strings.HasPrefix(contract.OpenAPI, "3.1") {
		t.Errorf("contract declares openapi %q, expected 3.1.x: nullable is expressed as a type "+
			"union in 3.1 and would be read wrongly in an earlier dialect", contract.OpenAPI)
	}

	// Every declared path must contribute at least one route. This is the same fact as
	// "no path declares zero operations", stated over the parsed result rather than the raw
	// document, so a parsing mistake cannot hide it.
	pathsWithOperations := map[string]bool{}
	for _, route := range contract.Routes {
		pathsWithOperations[route.Path] = true
	}
	for _, path := range contract.Paths {
		if !pathsWithOperations[path] {
			t.Errorf("path %q declares no operation", path)
		}
	}
	if len(contract.Routes) == 0 {
		t.Fatal("the contract declares no operations at all, so every comparison below would pass vacuously")
	}
	t.Logf("contract declares %d paths and %d operations", len(contract.Paths), len(contract.Routes))
}

// TestRouterAndContractDescribeTheSameRoutes is the drift check itself.
//
// A route in the router but not the contract is an endpoint no generated client can call. A
// route in the contract but not the router is a client calling something that no longer exists.
// Both fail here, naming the route.
func TestRouterAndContractDescribeTheSameRoutes(t *testing.T) {
	routerRoutes := loadRouterRoutes(t)
	contract := loadContract(t)

	// Guard against a parser that silently stopped matching: an empty or tiny inventory would
	// make the comparison pass while proving nothing.
	known := apicontract.Route{Method: "GET", Path: "/api/v1/stats"}
	found := false
	for _, route := range routerRoutes {
		if route == known {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("the router inventory does not contain %s, so the route extraction is not "+
			"reading the router source correctly: got %v", known, routerRoutes)
	}

	if drift := apicontract.CompareRoutes(routerRoutes, contract.Routes); len(drift) > 0 {
		t.Fatalf("the router and the contract disagree about the API:%s", describe(drift))
	}
	t.Logf("%d router routes match the contract", len(routerRoutes))
}

// TestRemovedRouteIsReportedByName simulates a developer deleting a route registration without
// updating the contract: the check must fail and name the route, not merely report a count.
func TestRemovedRouteIsReportedByName(t *testing.T) {
	src := readFile(t, routerFile)
	contract := loadContract(t)

	// "/stats" is registered exactly once, so removing its line removes exactly one route.
	edited, err := apicontract.ParseRouterSource(dropLineContaining(t, src, `v1group.GET("/stats"`))
	if err != nil {
		t.Fatalf("could not parse the edited router source: %v", err)
	}

	drift := apicontract.CompareRoutes(edited, contract.Routes)
	want := "GET /api/v1/stats"
	difference, ok := driftNamed(drift, apicontract.DriftNotInRouter, want)
	if !ok {
		t.Fatalf("removing %s from the router was not reported as a route the contract "+
			"describes but the router no longer serves:%s", want, describe(drift))
	}
	if !strings.Contains(difference.String(), want) {
		t.Errorf("the failure does not name the route: %q", difference.String())
	}
	if len(drift) != 1 {
		t.Errorf("removing one route should report one difference, got:%s", describe(drift))
	}
}

// TestAddedRouteIsReportedByName simulates a developer adding an endpoint and forgetting the
// contract. The check must fail and name the new route, which is the pressure that keeps the
// document current.
func TestAddedRouteIsReportedByName(t *testing.T) {
	src := readFile(t, routerFile)
	contract := loadContract(t)

	// A registration in the same style as the real ones, inserted inside the /api/v1 group.
	edited, err := apicontract.ParseRouterSource(addLineAfter(t, src, `v1group.GET("/stats"`,
		"\n\t\tv1group.GET(\"/legacy-probe\", v1.HandleStats(database))"))
	if err != nil {
		t.Fatalf("could not parse the edited router source: %v", err)
	}

	drift := apicontract.CompareRoutes(edited, contract.Routes)
	want := "GET /api/v1/legacy-probe"
	difference, ok := driftNamed(drift, apicontract.DriftNotInContract, want)
	if !ok {
		t.Fatalf("adding %s to the router was not reported as a route missing from the "+
			"contract:%s", want, describe(drift))
	}
	if !strings.Contains(difference.String(), want) {
		t.Errorf("the failure does not name the route: %q", difference.String())
	}
	if len(drift) != 1 {
		t.Errorf("adding one route should report one difference, got:%s", describe(drift))
	}
}

// TestRenamedPathParameterIsReportedAsARename covers the reason comparisons happen on path
// shapes rather than on strings: ":id" and "{id}" mean the same thing and must never be
// reported as drift, while "{id}" and "{movieID}" are different parameters to a generated
// client and must be.
func TestRenamedPathParameterIsReportedAsARename(t *testing.T) {
	router := []apicontract.Route{
		{Method: "GET", Path: "/api/v1/movies/:id"},
		{Method: "GET", Path: "/api/v1/movies/:id/versions"},
	}
	contract := []apicontract.Route{
		// Same route, same parameter name, different spelling: not drift.
		{Method: "GET", Path: "/api/v1/movies/{id}"},
		// Same route, renamed parameter: drift.
		{Method: "GET", Path: "/api/v1/movies/{movieID}/versions"},
	}

	drift := apicontract.CompareRoutes(router, contract)
	if len(drift) != 1 {
		t.Fatalf("expected exactly one difference (the rename), got:%s", describe(drift))
	}
	if drift[0].Kind != apicontract.DriftParamRenamed {
		t.Fatalf("a renamed parameter must be reported as %q, not as a missing or extra route: %s",
			apicontract.DriftParamRenamed, drift[0])
	}
	for _, name := range []string{"id", "movieID"} {
		if !strings.Contains(drift[0].String(), name) {
			t.Errorf("the failure must name both parameter spellings; %q omits %q",
				drift[0].String(), name)
		}
	}
}

// TestSDKPathsAreDeclaredInContract keeps the hand-written Go client and the contract from
// describing different APIs.
//
// The SDK duplicates the server's types on purpose (it must not import gin), which is exactly
// the situation in which two descriptions of one API drift apart. This check reads the path
// literals in the SDK and requires each to correspond to a path in the contract.
//
// Only non-test files are read: a test is allowed to call a path that does not exist in order to
// assert how a 404 looks.
func TestSDKPathsAreDeclaredInContract(t *testing.T) {
	contract := loadContract(t)

	entries, err := os.ReadDir(sdkDir)
	if err != nil {
		t.Fatalf("read %s: %v", sdkDir, err)
	}

	// A regex that stopped matching would make this check pass while proving nothing, so the
	// fact that it found the client's paths at all is asserted before they are trusted.
	total := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		shapes := apicontract.ExtractPathShapes(readFile(t, filepath.Join(sdkDir, name)))
		total += len(shapes)
		for _, shape := range shapes {
			// A literal that is only a prefix of the real path is accepted when some contract
			// path continues it: the SDK builds some paths by concatenation.
			if !contract.HasShape(shape) && !contract.HasShapePrefix(shape) {
				t.Errorf("%s builds the path %s, which the contract does not declare", name, shape)
			}
		}
	}

	if total == 0 {
		t.Fatal("no path literals were found in the SDK, so this check proved nothing")
	}
	t.Logf("checked %d SDK path literals against the contract", total)
}

// dropLineContaining returns src with the first line containing marker removed.
//
// Failing loudly when marker is absent matters: a simulation that silently edits nothing would
// report that the check catches removals when in fact it ran the unmodified source.
func dropLineContaining(t *testing.T, src []byte, marker string) []byte {
	t.Helper()
	lines := strings.Split(string(src), "\n")
	for i, line := range lines {
		if strings.Contains(line, marker) {
			remaining := make([]string, 0, len(lines)-1)
			remaining = append(remaining, lines[:i]...)
			remaining = append(remaining, lines[i+1:]...)
			return []byte(strings.Join(remaining, "\n"))
		}
	}
	t.Fatalf("no line contains %q, so the removal cannot be simulated", marker)
	return nil
}

// addLineAfter returns src with line inserted directly after the first line containing anchor.
func addLineAfter(t *testing.T, src []byte, anchor, line string) []byte {
	t.Helper()
	lines := strings.Split(string(src), "\n")
	for i, existing := range lines {
		if strings.Contains(existing, anchor) {
			updated := make([]string, 0, len(lines)+1)
			updated = append(updated, lines[:i+1]...)
			updated = append(updated, strings.TrimPrefix(line, "\n"))
			updated = append(updated, lines[i+1:]...)
			return []byte(strings.Join(updated, "\n"))
		}
	}
	t.Fatalf("no line contains %q, so the addition cannot be simulated", anchor)
	return nil
}

// driftNamed finds the one difference of the given kind about the given route.
func driftNamed(drift []apicontract.Drift, kind apicontract.DriftKind, route string) (apicontract.Drift, bool) {
	for _, difference := range drift {
		if difference.Kind == kind && difference.Route.String() == route {
			return difference, true
		}
	}
	return apicontract.Drift{}, false
}
