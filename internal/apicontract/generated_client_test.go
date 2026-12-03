package apicontract_test

// SC-004: a client derived from the contract alone can call the live API.
//
// WHY it is written this way: "generate a client with an off-the-shelf tool and run it" proves
// the contract is generateable, but it does not prove the generated client reaches this server —
// a generator will happily emit code for paths the service does not serve. The cheap, durable
// version of that claim is to derive the requests from the contract mechanically and require the
// real router to answer them: if a path or a parameter name in the contract is not the one the
// server serves, the request 404s and this test fails naming the operation.
//
// So nothing here hand-writes a path. The list of requests comes from api/openapi.yaml, the
// parameter names come from the same file, query values are derived from the declared schemas
// (including enum members and documented defaults), and the one request body is assembled by
// asking the validator which candidate object satisfies the declared schema. The only values
// supplied from outside are entity ids, which no contract can invent — and those are checked for
// completeness and staleness so the table cannot quietly diverge from the document.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"

	"llm-catalog/internal/apicontract"
)

// derivedRequest is one request built entirely from the contract.
type derivedRequest struct {
	path  string
	query map[string]string
	body  string
}

// TestContractDerivedRequestsAreServedByTheLiveAPI is SC-004.
func TestContractDerivedRequestsAreServedByTheLiveAPI(t *testing.T) {
	service := newLiveService(t)
	document, validator := loadContractDocument(t)

	operations, err := document.Operations()
	if err != nil {
		t.Fatalf("read the contract's operations: %v", err)
	}
	if len(operations) == 0 {
		t.Fatal("the contract declares no operations, so this check proved nothing")
	}

	seedValues := derivePathParameterValues(t, operations, service)
	ledger := newDriftLedger()

	served := map[string]bool{}
	for _, operation := range operations {
		operation := operation
		t.Run(operation.OperationID, func(t *testing.T) {
			request := deriveRequest(t, validator, operation, seedValues)
			recorder := service.request(operation.Method, request.path, request.query, request.body)
			served[operation.Path] = true

			if recorder.Code == http.StatusNotFound || recorder.Code == http.StatusMethodNotAllowed {
				t.Fatalf("a request built only from the contract got %d for %s %s. The "+
					"contract describes a path or a parameter name this server does not serve, "+
					"so a generated client would call nothing (body: %s)",
					recorder.Code, operation.Method, request.path,
					strings.TrimSpace(recorder.Body.String()))
			}

			statuses, err := operation.Statuses()
			if err != nil {
				t.Fatalf("read %s status codes: %v", operation, err)
			}
			if !containsString(statuses, strconv.Itoa(recorder.Code)) {
				t.Fatalf("%s answered %d for a conforming request, but the contract declares "+
					"only %v. A generated client has no branch for this status.", operation,
					recorder.Code, statuses)
			}

			violations := checkResponseAgainstContract(t, validator, operation, recorder)
			reportViolations(t, ledger, operation, recorder.Code, violations)
		})
	}

	ledger.checkPins(t)

	// Coverage: every path the contract declares was requested. A path that never got a request
	// would be a path this check silently excused.
	for _, path := range document.Paths() {
		if !served[path] {
			t.Errorf("the contract declares %q but no contract-derived request was issued for "+
				"it, so this check did not prove it is served", path)
		}
	}
	t.Logf("derived and issued %d requests covering %d declared paths", len(operations), len(served))
}

// TestContractPathDriftWouldBeDetected is the negative control for SC-004: it proves the check
// above can fail.
//
// Without it, "every derived request was served" could be true for the wrong reason — a request
// builder that quietly dropped the path, or a status assertion that accepted anything. Here the
// same machinery derives a request from a contract whose movie-list path has been moved, and the
// router must answer 404: the derivation really does reach the router, and a wrong path in the
// contract really would be caught.
func TestContractPathDriftWouldBeDetected(t *testing.T) {
	service := newLiveService(t)

	drifted := deriveContract(t, "openapi-moved-path.yaml", moveMoviesPath)
	operations, err := drifted.Operations()
	if err != nil {
		t.Fatalf("read the drifted contract's operations: %v", err)
	}

	var operation *apicontract.Operation
	for _, candidate := range operations {
		if candidate.OperationID == "listMovies" {
			operation = candidate
		}
	}
	if operation == nil {
		t.Fatal("the drifted contract no longer declares listMovies, so this control proves nothing")
	}
	if operation.Path == "/api/v1/movies" {
		t.Fatalf("the mutation did not move the path: it is still %q", operation.Path)
	}

	request := deriveRequest(t, apicontract.NewSchemaValidator(drifted), operation,
		derivePathParameterValues(t, operations, service))
	recorder := service.request(operation.Method, request.path, request.query, request.body)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("a request for the contract's own path %q answered %d, but the router serves "+
			"nothing there. Either the router answers unknown paths with something other than 404, "+
			"or the derivation is not sending the path it read from the contract — in which case "+
			"SC-004's check above proves nothing.", request.path, recorder.Code)
	}
	t.Logf("the moved path %q was answered 404 by the real router, so the SC-004 check can fail", request.path)
}

// moveMoviesPath renames the movie-list path, leaving everything else untouched.
func moveMoviesPath(root map[string]any) error {
	paths, err := objectAt(root, "paths")
	if err != nil {
		return err
	}
	item, present := paths["/api/v1/movies"]
	if !present {
		return fmt.Errorf("the contract no longer declares /api/v1/movies, so this mutation cannot apply")
	}
	if _, exists := paths["/api/v1/films"]; exists {
		return fmt.Errorf("the contract already declares /api/v1/films")
	}
	paths["/api/v1/films"] = item
	delete(paths, "/api/v1/movies")
	return nil
}

// derivePathParameterValues supplies, for every path parameter the contract declares, the value
// a caller must give a generated client.
//
// Entity ids are the one thing a contract cannot contain: it declares that `id` is an integer, not
// which row exists. Keying by operationId is what makes that unambiguous — `id` is a movie in
// getMovie and a version in getVersion, and a single name-keyed table would send the wrong value
// and produce a 404 that looks like a contract defect.
//
// The function also asserts that the table is complete and minimal: a path parameter with no
// value would leave a literal "{id}" in the request, and a value for a parameter the contract no
// longer declares is a table that has stopped describing the document.
func derivePathParameterValues(t *testing.T, operations []*apicontract.Operation, service *liveService) map[string]map[string]string {
	t.Helper()

	movieID := strconv.FormatInt(service.movieID, 10)
	versionID := strconv.FormatInt(service.versionID, 10)
	mutationMovieID := strconv.FormatInt(service.mutationMovieID, 10)
	providerID := service.providerIDs[0]

	seedValues := map[string]map[string]string{
		"getMovie":           {"id": movieID},
		"listMovieVersions":  {"id": movieID},
		"reprocessMovie":     {"id": mutationMovieID},
		"getVersion":         {"id": versionID},
		"listVersionStreams": {"id": versionID},
		"getCover":           {"movie_id": movieID},
		"getArtwork":         {"movie_id": movieID},
		"getProvider":        {"id": providerID},
		"updateProvider":     {"id": providerID},
	}

	used := map[string]bool{}
	for _, operation := range operations {
		if operation.OperationID == "" {
			t.Fatalf("%s declares no operationId, so a client generator cannot name the "+
				"function it produces and this table cannot key a value", operation)
		}
		parameters, err := operation.Parameters()
		if err != nil {
			t.Fatalf("read %s parameters: %v", operation, err)
		}
		for _, parameter := range parameters {
			if parameter.In != "path" {
				continue
			}
			// An enumerated parameter needs no external value: the contract itself says which
			// values are legal, so the request uses one of them.
			if _, enumerated := enumValueOf(parameter.Schema); enumerated {
				continue
			}
			key := operation.OperationID + "." + parameter.Name
			if _, supplied := seedValues[operation.OperationID][parameter.Name]; !supplied {
				t.Errorf("%s declares the path parameter %q and the contract does not enumerate "+
					"its values, so this check has no value to send it", operation, parameter.Name)
				continue
			}
			used[key] = true
		}
	}

	for operationID, parameters := range seedValues {
		for name := range parameters {
			if !used[operationID+"."+name] {
				t.Errorf("the value table supplies %q for %q, but the contract declares no such "+
					"path parameter; the table is stale and the value is not being used",
					name, operationID)
			}
		}
	}
	return seedValues
}

// deriveRequest builds the request a generated client would send for one operation.
func deriveRequest(t *testing.T, validator *apicontract.SchemaValidator,
	operation *apicontract.Operation, seedValues map[string]map[string]string) derivedRequest {
	t.Helper()

	parameters, err := operation.Parameters()
	if err != nil {
		t.Fatalf("read %s parameters: %v", operation, err)
	}

	pathValues := map[string]string{}
	query := map[string]string{}
	for _, parameter := range parameters {
		switch parameter.In {
		case "path":
			value, supplied := seedValues[operation.OperationID][parameter.Name]
			if !supplied {
				enumerated, ok := enumValueOf(parameter.Schema)
				if !ok {
					t.Fatalf("%s: no value for the path parameter %q", operation, parameter.Name)
				}
				value = enumerated
			}
			pathValues[parameter.Name] = value
		case "query":
			// Optional parameters are sent too. The contract documents a meaning for each one,
			// so a server that rejected a documented parameter would be a defect this check
			// should see; the documented defaults are asserted separately.
			value, ok := queryValueOf(t, operation, parameter)
			if !ok {
				t.Fatalf("%s: cannot derive a value for the query parameter %q from its schema",
					operation, parameter.Name)
			}
			query[parameter.Name] = value
		default:
			t.Fatalf("%s declares a %q parameter (%q), which this check does not yet send. "+
				"Extend it rather than letting the parameter go untested.", operation,
				parameter.In, parameter.Name)
		}
	}

	request := derivedRequest{path: resolvePathTemplate(t, operation.Path, pathValues)}
	if len(query) > 0 {
		request.query = query
	}

	body, declared, err := operation.RequestBody()
	if err != nil {
		t.Fatalf("read %s request body: %v", operation, err)
	}
	if declared {
		if body.JSONSchema == nil {
			t.Fatalf("%s declares a request body with no application/json schema, so this "+
				"check cannot build one", operation)
		}
		request.body = deriveJSONBody(t, validator, operation, body.JSONSchema)
	}
	return request
}

// queryValueOf derives a query value from the parameter's declared schema.
//
// The value is arbitrary but conforming: the contract fixes the type, the enum and the default,
// and any conforming value must be accepted. Where it declares a default, that default is used,
// which is also the value a generated client would send for an absent optional parameter.
func queryValueOf(t *testing.T, operation *apicontract.Operation, parameter apicontract.Parameter) (string, bool) {
	t.Helper()

	if enumerated, ok := enumValueOf(parameter.Schema); ok {
		return enumerated, true
	}
	if defaultValue, has := parameter.Schema["default"]; has {
		if formatted, ok := scalarString(defaultValue); ok {
			return formatted, true
		}
	}

	typeNames, err := plainTypeNames(parameter.Schema)
	if err != nil {
		t.Fatalf("%s: query parameter %q: %v", operation, parameter.Name, err)
	}
	for _, name := range typeNames {
		switch name {
		case "integer", "number":
			return "1", true
		case "boolean":
			return "true", true
		case "string":
			// minLength is the only string constraint this contract puts on a query parameter,
			// and satisfying it is what makes the value conforming rather than merely non-empty.
			length := 1
			if raw, has := parameter.Schema["minLength"]; has {
				if declared, ok := asFloatValue(raw); ok && declared > 1 {
					length = int(declared)
				}
			}
			return strings.Repeat("a", length), true
		}
	}
	return "", false
}

// deriveJSONBody assembles the smallest body the declared request schema accepts.
//
// It does not hand-write `{"enabled": true}`: it generates candidate objects — the empty object,
// then one object per declared property — and asks the validator which one the schema accepts.
// That is how a generated client resolves a required/anyOf body, and it means a change to the
// request contract is reflected here without anyone editing this function.
func deriveJSONBody(t *testing.T, validator *apicontract.SchemaValidator,
	operation *apicontract.Operation, schema map[string]any) string {
	t.Helper()

	candidates := []map[string]any{{}}
	properties, _ := schema["properties"].(map[string]any)
	for _, name := range sortedNames(properties) {
		propertySchema, _ := properties[name].(map[string]any)
		value, ok := placeholderValue(propertySchema)
		if !ok {
			continue
		}
		candidates = append(candidates, map[string]any{name: value})
	}

	var rejections []string
	for _, candidate := range candidates {
		encoded, err := json.Marshal(candidate)
		if err != nil {
			t.Fatalf("%s: encode the candidate body: %v", operation, err)
		}

		decoder := json.NewDecoder(bytes.NewReader(encoded))
		decoder.UseNumber()
		var instance any
		if err := decoder.Decode(&instance); err != nil {
			t.Fatalf("%s: decode the candidate body: %v", operation, err)
		}
		violations, err := validator.Validate(instance, schema)
		if err != nil {
			t.Fatalf("%s: the declared request schema cannot be checked: %v", operation, err)
		}
		if len(violations) == 0 {
			t.Logf("%s: derived the request body %s from the contract", operation, encoded)
			return string(encoded)
		}
		rejections = append(rejections, fmt.Sprintf("%s -> %v", encoded, violations))
	}

	t.Fatalf("%s: no candidate body satisfies the declared request schema. The candidates and "+
		"their violations were: %s", operation, strings.Join(rejections, "; "))
	return ""
}

// placeholderValue returns a conforming value for one property's schema.
func placeholderValue(schema map[string]any) (any, bool) {
	if schema == nil {
		return nil, false
	}
	if enumerated, ok := enumValueOf(schema); ok {
		return enumerated, true
	}
	typeNames, err := plainTypeNames(schema)
	if err != nil {
		return nil, false
	}
	for _, name := range typeNames {
		switch name {
		case "boolean":
			return true, true
		case "integer":
			return 1, true
		case "number":
			return 1, true
		case "string":
			length := 1
			if raw, has := schema["minLength"]; has {
				if declared, ok := asFloatValue(raw); ok && declared > 1 {
					length = int(declared)
				}
			}
			return strings.Repeat("a", length), true
		case "array":
			return []any{}, true
		case "object":
			return map[string]any{}, true
		}
	}
	return nil, false
}

// enumValueOf returns the first declared enum member, rendered as a query or path value.
func enumValueOf(schema map[string]any) (string, bool) {
	raw, has := schema["enum"]
	if !has {
		return "", false
	}
	values, ok := raw.([]any)
	if !ok || len(values) == 0 {
		return "", false
	}
	return scalarString(values[0])
}

// scalarString renders a scalar the way a client would put it in a URL or a body.
func scalarString(value any) (string, bool) {
	switch typed := value.(type) {
	case string:
		return typed, true
	case bool:
		return strconv.FormatBool(typed), true
	case int:
		return strconv.Itoa(typed), true
	case int64:
		return strconv.FormatInt(typed, 10), true
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64), true
	case json.Number:
		return typed.String(), true
	}
	return "", false
}

// plainTypeNames reads `type` from a parameter or property schema as a list of names.
func plainTypeNames(schema map[string]any) ([]string, error) {
	raw, has := schema["type"]
	if !has {
		return nil, fmt.Errorf("the schema declares no type")
	}
	switch value := raw.(type) {
	case string:
		return []string{value}, nil
	case []any:
		names := make([]string, 0, len(value))
		for _, entry := range value {
			name, ok := entry.(string)
			if !ok {
				return nil, fmt.Errorf("type list contains a %T, expected strings", entry)
			}
			names = append(names, name)
		}
		return names, nil
	}
	return nil, fmt.Errorf("type is a %T, expected a string or a list of strings", raw)
}

func sortedNames(object map[string]any) []string {
	names := make([]string, 0, len(object))
	for name := range object {
		names = append(names, name)
	}
	// A stable order keeps a failure message identical between runs (NFR-004).
	sort.Strings(names)
	return names
}
