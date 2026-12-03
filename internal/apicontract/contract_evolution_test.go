package apicontract_test

// SC-003: a compatible, additive change must pass; a breaking change must be rejected and name
// the field it broke.
//
// WHY this is the criterion that decides whether the contract is usable at all: a check that
// fails when someone adds an optional field is a check that gets disabled. The value of the
// whole feature depends on the two directions being distinguished — additive changes pass,
// renames and removals fail — and that distinction is only worth anything if it is exercised
// rather than asserted.
//
// The mutations run on *derived copies* of the published contract. The real file is never
// written: a test that edits the artifact under test cannot fail twice, and CI would leave the
// repository dirty. Each mutation names the anchor it edits and fails when that anchor is gone,
// so a future refactor of the contract cannot quietly turn a mutation into a no-op that passes.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"llm-catalog/internal/apicontract"
)

// TestAdditiveOptionalFieldPasses is the FR-007 direction.
//
// It proves three things, and none of them is an assertion about intent:
//  1. the published contract validates a real response;
//  2. a copy of the contract with one extra *optional* property still validates that same
//     response, and still declares exactly the routes the router serves, so an additive change
//     breaks no check;
//  3. the new property is genuinely new and genuinely accepted — the same body carrying the
//     field is *rejected* by the unmodified contract (because MovieListPage sets
//     additionalProperties: false) and accepted by the additive copy. Without that third step
//     the test would pass even if the mutation had done nothing.
func TestAdditiveOptionalFieldPasses(t *testing.T) {
	service := newLiveService(t)
	published, _ := loadContractDocument(t)

	instance, operation := captureMoviesPage(t, service, published)
	if violations := validateInstance(t, published, operation, instance, http.StatusOK); len(violations) > 0 {
		t.Fatalf("the published contract does not validate a real /api/v1/movies response, so "+
			"this test would be measuring existing drift rather than the effect of an additive "+
			"change: %v", violations)
	}

	// The same real body, in the same order, with the one field the additive copy introduces.
	extended, isObject := instance.(map[string]any)
	if !isObject {
		t.Fatalf("the /api/v1/movies response is a %T, expected a JSON object", instance)
	}
	extended["next_offset"] = json.Number("2")

	rejected := validateInstance(t, published, operation, extended, http.StatusOK)
	if !mentionsViolation(rejected, "next_offset", "additionalProperties") {
		t.Fatalf("the published contract accepted a body carrying next_offset. MovieListPage "+
			"declares additionalProperties: false, so this means either the mutation below is "+
			"not the reason the additive copy passes, or the validator is not enforcing "+
			"additionalProperties. Violations were: %v", rejected)
	}

	additive := deriveContract(t, "openapi-additive.yaml", addOptionalPagingField)

	// The field really is declared in the derived copy: a mutation that silently did nothing
	// would make every assertion below vacuous.
	if _, err := objectAt(additive.Root(), "components", "schemas", "MovieListPage", "properties", "next_offset"); err != nil {
		t.Fatalf("the additive copy does not declare next_offset, so the mutation did not "+
			"apply: %v", err)
	}

	if violations := validateInstance(t, additive,
		lookUpOperation(t, operationsByRoute(t, additive), http.MethodGet, "/api/v1/movies"),
		extended, http.StatusOK); len(violations) > 0 {
		t.Errorf("an optional new field must not fail validation, but the additive copy "+
			"rejected the same response: %v", violations)
	}

	// The additive change must not disturb the route inventory either: an optional field is not
	// an excuse for a route to move.
	routerRoutes := loadRouterRoutes(t)
	if drift := apicontract.CompareRoutes(routerRoutes, additiveOperationRoutes(t, additive)); len(drift) > 0 {
		t.Errorf("the additive copy of the contract no longer matches the router:%s", describe(drift))
	}
}

// TestRenamedRequiredFieldIsRejected is the other half of SC-003.
//
// A rename is the breaking change that is easiest to ship by accident: nothing fails to
// compile, and the client that reads the old name gets a zero value instead of an error. The
// check must reject it and name both names, because "the response does not match" sends the
// reader to a 1400-line document.
func TestRenamedRequiredFieldIsRejected(t *testing.T) {
	service := newLiveService(t)
	published, _ := loadContractDocument(t)

	instance, _ := captureMoviesPage(t, service, published)
	if violations := validateInstance(t, published,
		lookUpOperation(t, operationsByRoute(t, published), http.MethodGet, "/api/v1/movies"),
		instance, http.StatusOK); len(violations) > 0 {
		t.Fatalf("the published contract does not validate a real /api/v1/movies response: %v", violations)
	}

	renamed := deriveContract(t, "openapi-renamed.yaml", renameRequiredPagingField)

	// The operation has to be looked up in the renamed copy: its schemas resolve against that
	// document, and reusing the published operation would validate against the published $refs.
	operation := lookUpOperation(t, operationsByRoute(t, renamed), http.MethodGet, "/api/v1/movies")
	violations := validateInstance(t, renamed, operation, instance, http.StatusOK)
	if len(violations) == 0 {
		t.Fatal("renaming a required field passed validation. A client generated from this " +
			"contract would read `total` and silently get a zero value, which is exactly the " +
			"breakage the contract exists to prevent")
	}

	// Both sides of the rename must be named: the field the service still sends and the field
	// the contract now demands. Naming only one leaves the reader to reconstruct the diff.
	//
	// The paths differ because of how the two rules attach: `required` applies to the object, so
	// it is reported at the root and names the member in its message, while an undeclared
	// member is reported at the member's own path.
	if !messageMentions(violations, "count") {
		t.Errorf("the rejection does not name the field the service still sends (count): %v", violations)
	}
	if !messageMentions(violations, "total") {
		t.Errorf("the rejection does not name the field the contract now requires (total): %v", violations)
	}
	t.Logf("renaming count to total was rejected with %d violation(s), naming both fields", len(violations))
}

// ---------------------------------------------------------------------------
// Capturing a real body
// ---------------------------------------------------------------------------

// captureMoviesPage requests the movie list from the real service and decodes the body the way
// a generated client would, with numbers kept exact.
func captureMoviesPage(t *testing.T, service *liveService, document *apicontract.Document) (any, *apicontract.Operation) {
	t.Helper()

	operation := lookUpOperation(t, operationsByRoute(t, document), http.MethodGet, "/api/v1/movies")
	recorder := service.request(http.MethodGet, "/api/v1/movies", nil, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/movies answered %d: %s", recorder.Code, recorder.Body.String())
	}

	decoder := json.NewDecoder(bytes.NewReader(recorder.Body.Bytes()))
	decoder.UseNumber()
	var instance any
	if err := decoder.Decode(&instance); err != nil {
		t.Fatalf("decode the movie list body %q: %v", recorder.Body.String(), err)
	}
	return instance, operation
}

// validateInstance checks instance against the schema document declares for operation's status.
//
// The document is a parameter rather than a receiver on purpose: the published contract and its
// mutated copies are different documents, and each must validate against its own $refs.
func validateInstance(t *testing.T, document *apicontract.Document, operation *apicontract.Operation,
	instance any, status int) []apicontract.Violation {
	t.Helper()

	response, declared, err := operation.Response(strconv.Itoa(status))
	if err != nil {
		t.Fatalf("read the contract's %d response for %s: %v", status, operation, err)
	}
	if !declared {
		t.Fatalf("%s does not declare a %d response", operation, status)
	}
	schema, hasJSONSchema := response.JSONSchema()
	if !hasJSONSchema || schema == nil {
		t.Fatalf("%s declares no JSON schema for %d, so there is nothing to validate against",
			operation, status)
	}

	violations, err := apicontract.NewSchemaValidator(document).Validate(instance, schema)
	if err != nil {
		// A schema the validator cannot express is a failure of the check, never a pass.
		t.Fatalf("cannot validate %s %d against the contract: %v", operation, status, err)
	}
	return violations
}

// mentionsViolation reports whether any violation is about the given instance path and keyword.
func mentionsViolation(violations []apicontract.Violation, instancePath, keyword string) bool {
	for _, violation := range violations {
		if violation.InstancePath == instancePath && violation.Keyword == keyword {
			return true
		}
	}
	return false
}

// messageMentions reports whether any violation's message names the given field. A `required`
// violation is attached to the object that is missing a member, not to the missing member, so the
// field name can only be found in the message.
func messageMentions(violations []apicontract.Violation, field string) bool {
	for _, violation := range violations {
		if strings.Contains(violation.Message, `"`+field+`"`) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Derived contract copies
// ---------------------------------------------------------------------------

// deriveContract writes a mutated copy of the published contract to a temporary directory, loads
// it from disk, and returns it.
//
// It is derived rather than checked in because a second copy of a 1400-line document is a second
// source of truth: the day the real contract changes, the copy keeps passing and the test starts
// proving something about a document nobody publishes.
func deriveContract(t *testing.T, name string, mutate func(root map[string]any) error) *apicontract.Document {
	t.Helper()

	var root map[string]any
	if err := yaml.Unmarshal(readFile(t, contractFile), &root); err != nil {
		t.Fatalf("decode the published contract: %v", err)
	}
	if err := mutate(root); err != nil {
		t.Fatalf("apply the %q mutation: %v", name, err)
	}
	encoded, err := yaml.Marshal(root)
	if err != nil {
		t.Fatalf("encode the %q copy: %v", name, err)
	}

	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatalf("write %q: %v", path, err)
	}
	document, err := apicontract.LoadDocumentFile(path)
	if err != nil {
		t.Fatalf("the derived copy %q does not parse: %v", name, err)
	}

	// A copy that lost its routes would make every drift comparison fail for the wrong reason,
	// so the copy's inventory is checked here, once, before it is used as evidence.
	routes, err := apicontract.ParseContract(encoded)
	if err != nil {
		t.Fatalf("the derived copy %q is not a readable contract: %v", name, err)
	}
	if len(routes.Problems) > 0 {
		t.Fatalf("the derived copy %q has structural defects: %s", name, strings.Join(routes.Problems, "; "))
	}
	if len(routes.Routes) == 0 {
		t.Fatalf("the derived copy %q declares no operations", name)
	}
	t.Logf("derived %q in %s: %d operations", name, path, len(routes.Routes))
	return document
}

// additiveOperationRoutes returns the operations a derived document declares, as a route
// inventory comparable with the router's.
func additiveOperationRoutes(t *testing.T, document *apicontract.Document) []apicontract.Route {
	t.Helper()

	operations, err := document.Operations()
	if err != nil {
		t.Fatalf("read the derived contract's operations: %v", err)
	}
	routes := make([]apicontract.Route, 0, len(operations))
	for _, operation := range operations {
		routes = append(routes, apicontract.Route{Method: operation.Method, Path: operation.Path})
	}
	return routes
}

// addOptionalPagingField adds one optional property to the movie list envelope.
//
// It is the smallest realistic additive change: a new paging hint that a client generated before
// it existed can ignore. MovieListPage is the right place for the demonstration precisely
// because it sets additionalProperties: false — an additive change has to be *declared* there,
// so the test cannot pass by accident.
func addOptionalPagingField(root map[string]any) error {
	properties, err := objectAt(root, "components", "schemas", "MovieListPage", "properties")
	if err != nil {
		return err
	}
	if _, exists := properties["next_offset"]; exists {
		return fmt.Errorf("the contract already declares MovieListPage.next_offset, so this " +
			"mutation would not be additive")
	}
	properties["next_offset"] = map[string]any{
		"type": "integer",
		"description": "Offset of the next page. Optional and additive: a client generated " +
			"before this field existed keeps working.",
	}
	return nil
}

// renameRequiredPagingField renames MovieListPage.count to total, in both `properties` and
// `required`.
//
// Renaming instead of deleting is deliberate: it is the change that compiles, passes every Go
// test, and silently gives every client a zero value.
func renameRequiredPagingField(root map[string]any) error {
	page, err := objectAt(root, "components", "schemas", "MovieListPage")
	if err != nil {
		return err
	}
	properties, err := objectAt(page, "properties")
	if err != nil {
		return err
	}
	countSchema, exists := properties["count"]
	if !exists {
		return fmt.Errorf("MovieListPage no longer declares count, so this mutation cannot apply")
	}
	delete(properties, "count")
	properties["total"] = countSchema

	rawRequired, exists := page["required"]
	if !exists {
		return fmt.Errorf("MovieListPage declares no required list")
	}
	required, ok := rawRequired.([]any)
	if !ok {
		return fmt.Errorf("MovieListPage.required is a %T, expected a list", rawRequired)
	}
	renamed := make([]any, 0, len(required))
	found := false
	for _, entry := range required {
		if name, _ := entry.(string); name == "count" {
			renamed = append(renamed, "total")
			found = true
			continue
		}
		renamed = append(renamed, entry)
	}
	if !found {
		return fmt.Errorf("MovieListPage.required does not list count, so this mutation would " +
			"not make total required")
	}
	page["required"] = renamed
	return nil
}

// objectAt walks a decoded document to an object, naming the path it could not follow. A
// mutation that cannot find its anchor must fail loudly: silently editing nothing would report
// that the checks behave correctly while they were never exercised.
func objectAt(root any, keys ...string) (map[string]any, error) {
	node := root
	for index, key := range keys {
		object, ok := node.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: cannot look up %q inside a %T",
				strings.Join(keys[:index], "/"), key, node)
		}
		child, present := object[key]
		if !present {
			return nil, fmt.Errorf("%s: %q is absent", strings.Join(keys[:index], "/"), key)
		}
		node = child
	}
	object, ok := node.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is a %T, expected an object", strings.Join(keys, "/"), node)
	}
	return object, nil
}
