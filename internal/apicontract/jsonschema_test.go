package apicontract_test

// Unit tests for the validator and the document reader, written against
// testdata/validator-fixture.yaml rather than against api/openapi.yaml.
//
// WHY a separate, tiny fixture: the published contract is the artifact under test, so it cannot
// also be the control that proves the validator catches anything. If the validator accepted
// silently, every check against the real contract would still be green. Each test below asserts a
// violation exists at a specific path with a specific keyword — an assertion that can fail — and
// the fail-closed tests assert that a schema the validator cannot express produces an error
// instead of a pass.

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"llm-catalog/internal/apicontract"
)

const validatorFixture = "testdata/validator-fixture.yaml"

func loadValidatorFixture(t *testing.T) (*apicontract.Document, *apicontract.SchemaValidator) {
	t.Helper()

	document, err := apicontract.LoadDocumentFile(validatorFixture)
	if err != nil {
		t.Fatalf("load %s: %v", validatorFixture, err)
	}
	return document, apicontract.NewSchemaValidator(document)
}

// envelopeSchema resolves the fixture's Envelope schema, which every assertion below is
// written against.
func envelopeSchema(t *testing.T, document *apicontract.Document) map[string]any {
	t.Helper()

	schema, err := document.ResolveObject("#/components/schemas/Envelope")
	if err != nil {
		t.Fatalf("resolve Envelope: %v", err)
	}
	return schema
}

// decodeValue decodes JSON the way the live checks do: numbers stay exact.
func decodeValue(t *testing.T, text string) any {
	t.Helper()

	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %q: %v", text, err)
	}
	return value
}

// validEnvelope is the conforming instance: it uses every keyword the fixture declares,
// including a null for the union-typed member and an anyOf choice inside a nested object. If the
// validator rejected this, every "rejects X" test below would prove nothing about X.
const validEnvelope = `{
  "count": 2,
  "items": [
    {"id": 1, "tags": ["one", "two"], "nested": {"left": 1.5}},
    {"id": 2, "tags": [], "nested": {"right": true}}
  ],
  "label": "alpha",
  "nullable_note": null,
  "kind": "fixture"
}`

// TestValidatorAcceptsAConformingInstance is the baseline the rejections are measured against.
func TestValidatorAcceptsAConformingInstance(t *testing.T) {
	document, validator := loadValidatorFixture(t)
	schema := envelopeSchema(t, document)

	violations, err := validator.Validate(decodeValue(t, validEnvelope), schema)
	if err != nil {
		t.Fatalf("the fixture's own schema could not be checked: %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("a conforming instance was rejected: %v", violations)
	}
}

// TestValidatorRejectsEachDeclaredRule is the proof that the checks above can fail.
func TestValidatorRejectsEachDeclaredRule(t *testing.T) {
	document, validator := loadValidatorFixture(t)
	schema := envelopeSchema(t, document)

	cases := []struct {
		name     string
		mutate   func(envelope map[string]any)
		wantPath string
		wantWord string
	}{
		{
			name:     "a missing required member",
			mutate:   func(envelope map[string]any) { delete(envelope, "count") },
			wantPath: "",
			wantWord: `"count" is required`,
		},
		{
			name:     "a required member of the wrong type",
			mutate:   func(envelope map[string]any) { envelope["count"] = json.Number("3.5") },
			wantPath: "count",
			wantWord: "the contract declares integer",
		},
		{
			name:     "an undeclared member",
			mutate:   func(envelope map[string]any) { envelope["surprise"] = "hello" },
			wantPath: "surprise",
			wantWord: "additionalProperties: false",
		},
		{
			name:     "a value outside the enum",
			mutate:   func(envelope map[string]any) { envelope["label"] = "gamma" },
			wantPath: "label",
			wantWord: "allows only",
		},
		{
			name:     "a value other than the declared const",
			mutate:   func(envelope map[string]any) { envelope["kind"] = "something-else" },
			wantPath: "kind",
			wantWord: "constant",
		},
		{
			name: "a violation inside an array element",
			mutate: func(envelope map[string]any) {
				items := envelope["items"].([]any)
				items[0].(map[string]any)["id"] = "not a number"
			},
			wantPath: "items[0].id",
			wantWord: "the contract declares integer",
		},
		{
			name: "a missing required member of an array element",
			mutate: func(envelope map[string]any) {
				items := envelope["items"].([]any)
				delete(items[1].(map[string]any), "tags")
			},
			wantPath: "items[1]",
			wantWord: `"tags" is required`,
		},
		{
			name: "an object that satisfies no anyOf branch",
			mutate: func(envelope map[string]any) {
				items := envelope["items"].([]any)
				items[0].(map[string]any)["nested"] = map[string]any{}
			},
			wantPath: "items[0].nested",
			wantWord: "none of the declared alternatives",
		},
	}

	for _, testCase := range cases {
		testCase := testCase
		t.Run(testCase.name, func(t *testing.T) {
			// A fresh decode per case keeps the mutations independent: a shared map would let
			// one case's edit satisfy or mask the next one's assertion.
			envelope := decodeValue(t, validEnvelope).(map[string]any)
			testCase.mutate(envelope)

			violations, err := validator.Validate(envelope, schema)
			if err != nil {
				t.Fatalf("validate: %v", err)
			}
			if len(violations) == 0 {
				t.Fatalf("%s was accepted, so nothing validates that rule", testCase.name)
			}

			var reported []string
			for _, violation := range violations {
				if violation.InstancePath != testCase.wantPath {
					continue
				}
				if !strings.Contains(violation.Message, testCase.wantWord) {
					reported = append(reported, "message does not mention "+testCase.wantWord+": "+violation.String())
					continue
				}
				return
			}
			t.Fatalf("%s must be reported at %q mentioning %q. Violations were: %v %v",
				testCase.name, testCase.wantPath, testCase.wantWord, violations, reported)
		})
	}
}

// TestValidatorFailsClosedOnSchemasItCannotExpress is the guarantee that makes every green result
// here meaningful: an unimplemented keyword is an error, never a silent pass.
func TestValidatorFailsClosedOnSchemasItCannotExpress(t *testing.T) {
	_, validator := loadValidatorFixture(t)
	instance := decodeValue(t, `{"value": 1}`)

	cases := []struct {
		name   string
		schema map[string]any
		want   string
	}{
		{
			name:   "oneOf",
			schema: map[string]any{"oneOf": []any{map[string]any{"type": "integer"}}},
			want:   "oneOf",
		},
		{
			name:   "a pattern",
			schema: map[string]any{"type": "string", "pattern": "^a+$"},
			want:   "pattern",
		},
		{
			name:   "the OpenAPI 3.0 nullable spelling",
			schema: map[string]any{"type": "string", "nullable": true},
			want:   "nullable",
		},
		{
			name:   "a keyword nobody has heard of",
			schema: map[string]any{"type": "object", "assertedByMagic": true},
			want:   "assertedByMagic",
		},
		{
			name:   "a missing schema",
			schema: nil,
			want:   "no schema",
		},
	}

	for _, testCase := range cases {
		testCase := testCase
		t.Run(testCase.name, func(t *testing.T) {
			violations, err := validator.Validate(instance, testCase.schema)
			if err == nil {
				t.Fatalf("a schema using %s was reported as validated (%v) instead of failing "+
					"closed; a check that ignores what it cannot read is worse than no check",
					testCase.name, violations)
			}
			if !strings.Contains(err.Error(), testCase.want) {
				t.Errorf("the failure does not name %q: %v", testCase.want, err)
			}
		})
	}

	// A $ref that does not exist must also be an error rather than an unconstrained pass.
	if _, err := validator.Validate(instance, map[string]any{"$ref": "#/components/schemas/Absent"}); err == nil {
		t.Error("an unresolvable $ref was treated as satisfied")
	} else if !strings.Contains(err.Error(), "Absent") {
		t.Errorf("the failure does not name the missing pointer: %v", err)
	}
}

// TestDocumentReadsAndMergesParameters covers the inheritance rule a generated client depends on:
// an operation inherits the path item's parameters and may override one by name.
func TestDocumentReadsAndMergesParameters(t *testing.T) {
	document, _ := loadValidatorFixture(t)
	operations, err := document.Operations()
	if err != nil {
		t.Fatalf("read operations: %v", err)
	}
	if len(operations) != 2 {
		t.Fatalf("the fixture declares %d operations, expected 2", len(operations))
	}

	var byID *apicontract.Operation
	for _, operation := range operations {
		if operation.OperationID == "getFixtureByID" {
			byID = operation
		}
	}
	if byID == nil {
		t.Fatal("the fixture's path-item-parameter operation was not read")
	}

	parameters, err := byID.Parameters()
	if err != nil {
		t.Fatalf("read parameters: %v", err)
	}
	observed := map[string]apicontract.Parameter{}
	for _, parameter := range parameters {
		observed[parameter.In+"."+parameter.Name] = parameter
	}

	if len(observed) != 2 {
		t.Fatalf("expected the inherited id and the overridden verbose, got %v", observed)
	}
	if id, found := observed["path.id"]; !found || !id.Required {
		t.Errorf("the inherited path parameter is missing or optional: %+v", id)
	}
	verbose, found := observed["query.verbose"]
	if !found {
		t.Fatalf("the operation-level override was not merged in; got %v", observed)
	}
	if !verbose.Required {
		t.Error("the operation-level definition sets required: true, which must override the " +
			"inherited optional definition; a client that omits it would be rejected by the server")
	}
	if verbose.Schema["type"] != "boolean" {
		t.Errorf("the override's schema was not used: %v", verbose.Schema)
	}
}

// TestDocumentRejectsAPathWithoutAnOperation keeps the reader as strict as the inventory path: a
// path a client generator cannot see must not be skipped silently.
//
// The rule lives in Operations() rather than in ParseDocument, because parsing can only report
// what the YAML says while the reader is the thing that turns paths into callable operations.
func TestDocumentRejectsAPathWithoutAnOperation(t *testing.T) {
	document, err := apicontract.ParseDocument([]byte(`
openapi: 3.1.0
paths:
  /orphan:
    summary: a path item with no operation
`))
	if err != nil {
		t.Fatalf("the document itself parses: %v", err)
	}

	if _, err := document.Operations(); err == nil {
		t.Fatal("a path declaring no operation produced an operation inventory, so the orphan path " +
			"was accepted instead of reported")
	} else if !strings.Contains(err.Error(), "no operation") {
		t.Errorf("the failure does not say what is wrong: %v", err)
	}
}

// TestOperationResolvesResponseRefs covers the reference form the contract uses for its shared
// error responses: `"500": {$ref: "#/components/responses/InternalError"}`.
func TestOperationResolvesResponseRefs(t *testing.T) {
	document, validator := loadValidatorFixture(t)
	operations, err := document.Operations()
	if err != nil {
		t.Fatalf("read operations: %v", err)
	}

	var operation *apicontract.Operation
	for _, candidate := range operations {
		if candidate.OperationID == "getFixtureByID" {
			operation = candidate
		}
	}
	if operation == nil {
		t.Fatal("the fixture operation was not read")
	}

	response, declared, err := operation.Response("404")
	if err != nil {
		t.Fatalf("read the 404 response: %v", err)
	}
	if !declared {
		t.Fatal("the fixture declares a 404 response that was not found")
	}
	schema, hasJSON := response.JSONSchema()
	if !hasJSON || schema == nil {
		t.Fatal("the $ref response resolved to no JSON schema")
	}

	violations, err := validator.Validate(decodeValue(t, `{"error":"no fixture has this id"}`), schema)
	if err != nil {
		t.Fatalf("validate against the resolved schema: %v", err)
	}
	if len(violations) != 0 {
		t.Errorf("a conforming error body was rejected: %v", violations)
	}

	// The resolved schema has to be the Error schema, not an empty one: without this the test
	// would pass for a response that declared no constraints at all.
	violations, err = validator.Validate(decodeValue(t, `{"code":404}`), schema)
	if err != nil {
		t.Fatalf("validate a non-conforming body: %v", err)
	}
	if len(violations) == 0 {
		t.Error("the resolved 404 schema accepted a body with no `error` member, so the $ref did " +
			"not resolve to the Error schema")
	}
}
