package apicontract_test

// SC-005: every endpoint's live response validates against the contract, including error
// responses, and anything not exercised is listed here with a reason.
//
// WHY this test exists separately from the drift check: routes.go proves the contract and the
// router agree about *which* endpoints exist. That catches a deleted route and nothing else. A
// renamed JSON member, a changed type, a dropped required field or an error body that stopped
// being `{"error": ...}` all pass the drift check while breaking every generated client. The
// only way to catch those is to call the running service and validate what it actually sent.
//
// The scope is deliberately the whole surface, not a happy-path sample: each operation is
// exercised for a success response, and every operation that has an error response gets at
// least one exercised too. checkCoverageIsExplicit then proves the claim — every
// operation and status code the document declares is either exercised by a case below or named
// in excludedLiveResponses with a reason, so an endpoint can never drop out of this check
// quietly.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"llm-catalog/internal/apicontract"
)

// liveCase is one request to issue and the status the contract says must come back.
type liveCase struct {
	// name identifies the case in a failure message.
	name string
	// method and path are the contract's spelling, so the case is looked up in the document
	// rather than in a hand-maintained copy of the route table.
	method string
	path   string
	// pathValues fill the path template's parameters.
	pathValues map[string]string
	// query carries the query parameters to send.
	query map[string]string
	// body is sent as application/json when non-empty.
	body string
	// wantStatus is the status the contract declares for this scenario.
	wantStatus int
}

// liveCases returns the cases that run against a seeded service.
//
// Every case names a scenario a client can actually be in: the row exists, the row does not,
// the id is not a number, the body sets nothing. "The happy path only" would leave the error
// shapes — the exact thing a generated client branches on — unverified.
func liveCases(service *liveService) []liveCase {
	movieID := strconv.FormatInt(service.movieID, 10)
	versionID := strconv.FormatInt(service.versionID, 10)
	mutationID := strconv.FormatInt(service.mutationMovieID, 10)
	providerID := service.providerIDs[0]

	return []liveCase{
		// Liveness.
		{name: "health-200", method: http.MethodGet, path: "/health", wantStatus: http.StatusOK},

		// Movie list.
		{name: "movies-200", method: http.MethodGet, path: "/api/v1/movies", wantStatus: http.StatusOK},
		{name: "movies-200-page", method: http.MethodGet, path: "/api/v1/movies",
			query: map[string]string{"limit": "1", "offset": "1"}, wantStatus: http.StatusOK},

		// Movie detail: the success shape, a non-integer id, and an id that does not exist.
		{name: "movie-200", method: http.MethodGet, path: "/api/v1/movies/{id}",
			pathValues: map[string]string{"id": movieID}, wantStatus: http.StatusOK},
		// A movie with no versions must send `versions: null`, which is the nullable branch of
		// the contract's `[array, "null"]` union. Without this case the union is only ever
		// exercised on its array side, so a change that started sending `[]` — or crashed on a
		// nil slice — would go unnoticed.
		{name: "movie-200-no-versions", method: http.MethodGet, path: "/api/v1/movies/{id}",
			pathValues: map[string]string{"id": mutationID}, wantStatus: http.StatusOK},
		{name: "movie-400", method: http.MethodGet, path: "/api/v1/movies/{id}",
			pathValues: map[string]string{"id": "not-a-number"}, wantStatus: http.StatusBadRequest},
		{name: "movie-404", method: http.MethodGet, path: "/api/v1/movies/{id}",
			pathValues: map[string]string{"id": "999999"}, wantStatus: http.StatusNotFound},

		// A movie's versions. An unknown movie is an empty collection, not an error, so only a
		// non-integer id has an error response here.
		{name: "movie-versions-200", method: http.MethodGet, path: "/api/v1/movies/{id}/versions",
			pathValues: map[string]string{"id": movieID}, wantStatus: http.StatusOK},
		{name: "movie-versions-400", method: http.MethodGet, path: "/api/v1/movies/{id}/versions",
			pathValues: map[string]string{"id": "not-a-number"}, wantStatus: http.StatusBadRequest},

		// Re-processing: a mutation, run against its own movie so the read cases above are not
		// affected by the status columns it resets.
		{name: "reprocess-200", method: http.MethodPost, path: "/api/v1/movies/{id}/reprocess",
			pathValues: map[string]string{"id": mutationID}, wantStatus: http.StatusOK},
		{name: "reprocess-400", method: http.MethodPost, path: "/api/v1/movies/{id}/reprocess",
			pathValues: map[string]string{"id": "not-a-number"}, wantStatus: http.StatusBadRequest},
		{name: "reprocess-404", method: http.MethodPost, path: "/api/v1/movies/{id}/reprocess",
			pathValues: map[string]string{"id": "999999"}, wantStatus: http.StatusNotFound},

		// Version detail and its streams.
		{name: "version-200", method: http.MethodGet, path: "/api/v1/versions/{id}",
			pathValues: map[string]string{"id": versionID}, wantStatus: http.StatusOK},
		{name: "version-400", method: http.MethodGet, path: "/api/v1/versions/{id}",
			pathValues: map[string]string{"id": "not-a-number"}, wantStatus: http.StatusBadRequest},
		{name: "version-404", method: http.MethodGet, path: "/api/v1/versions/{id}",
			pathValues: map[string]string{"id": "999999"}, wantStatus: http.StatusNotFound},
		{name: "version-streams-200", method: http.MethodGet, path: "/api/v1/versions/{id}/streams",
			pathValues: map[string]string{"id": versionID}, wantStatus: http.StatusOK},
		{name: "version-streams-400", method: http.MethodGet, path: "/api/v1/versions/{id}/streams",
			pathValues: map[string]string{"id": "not-a-number"}, wantStatus: http.StatusBadRequest},

		// Search: a query that matches the seeded row, and the documented 400 for no query.
		{name: "search-200", method: http.MethodGet, path: "/api/v1/search",
			query: map[string]string{"q": "Shawshank"}, wantStatus: http.StatusOK},
		{name: "search-400", method: http.MethodGet, path: "/api/v1/search",
			wantStatus: http.StatusBadRequest},

		// Counters.
		{name: "stats-200", method: http.MethodGet, path: "/api/v1/stats", wantStatus: http.StatusOK},

		// Provider state monitoring.
		{name: "provider-states-200", method: http.MethodGet, path: "/api/v1/provider-states",
			wantStatus: http.StatusOK},

		// Provider inspection and configuration.
		{name: "providers-200", method: http.MethodGet, path: "/api/v1/providers", wantStatus: http.StatusOK},
		{name: "provider-200", method: http.MethodGet, path: "/api/v1/providers/{id}",
			pathValues: map[string]string{"id": providerID}, wantStatus: http.StatusOK},
		{name: "provider-404", method: http.MethodGet, path: "/api/v1/providers/{id}",
			pathValues: map[string]string{"id": "no-such-provider"}, wantStatus: http.StatusNotFound},
		{name: "provider-patch-200", method: http.MethodPatch, path: "/api/v1/providers/{id}",
			pathValues: map[string]string{"id": providerID}, body: `{"enabled":true}`,
			wantStatus: http.StatusOK},
		{name: "provider-patch-400-empty", method: http.MethodPatch, path: "/api/v1/providers/{id}",
			pathValues: map[string]string{"id": providerID}, body: `{}`, wantStatus: http.StatusBadRequest},
		{name: "provider-patch-400-not-an-object", method: http.MethodPatch, path: "/api/v1/providers/{id}",
			pathValues: map[string]string{"id": providerID}, body: `"not an object"`,
			wantStatus: http.StatusBadRequest},
		{name: "provider-patch-404", method: http.MethodPatch, path: "/api/v1/providers/{id}",
			pathValues: map[string]string{"id": "no-such-provider"}, body: `{"enabled":true}`,
			wantStatus: http.StatusNotFound},

		// Covers: the image itself, a non-integer id, and a movie with no cover stored.
		{name: "cover-200", method: http.MethodGet, path: "/api/v1/covers/{movie_id}",
			pathValues: map[string]string{"movie_id": movieID}, wantStatus: http.StatusOK},
		{name: "cover-400", method: http.MethodGet, path: "/api/v1/covers/{movie_id}",
			pathValues: map[string]string{"movie_id": "not-a-number"}, wantStatus: http.StatusBadRequest},
		{name: "cover-404", method: http.MethodGet, path: "/api/v1/covers/{movie_id}",
			pathValues: map[string]string{"movie_id": "999999"}, wantStatus: http.StatusNotFound},

		// Artwork: the same three shapes, plus the closed set of artwork kinds.
		{name: "artwork-200", method: http.MethodGet, path: "/api/v1/artwork/{movie_id}/{type}",
			pathValues: map[string]string{"movie_id": movieID, "type": "logo"}, wantStatus: http.StatusOK},
		{name: "artwork-400-bad-type", method: http.MethodGet, path: "/api/v1/artwork/{movie_id}/{type}",
			pathValues: map[string]string{"movie_id": movieID, "type": "poster"}, wantStatus: http.StatusBadRequest},
		{name: "artwork-400-bad-id", method: http.MethodGet, path: "/api/v1/artwork/{movie_id}/{type}",
			pathValues: map[string]string{"movie_id": "not-a-number", "type": "logo"}, wantStatus: http.StatusBadRequest},
		{name: "artwork-404", method: http.MethodGet, path: "/api/v1/artwork/{movie_id}/{type}",
			pathValues: map[string]string{"movie_id": "999999", "type": "logo"}, wantStatus: http.StatusNotFound},
	}
}

// internalErrorCases are the same operations driven against a service whose database has been
// closed, which is the only way to make a real handler take its fault path without inventing a
// handler that no deployment runs.
//
// WHY this rather than marking the 500 responses "excluded": the generic fault body is the one
// every client sees when something goes wrong, so it is the error shape most worth proving. A
// closed handle makes the real SQL call fail, the real respondInternalError run, and the real
// JSON marshalling happen — the only thing that changes is the cause.
func internalErrorCases(service *liveService) []liveCase {
	movieID := strconv.FormatInt(service.movieID, 10)
	versionID := strconv.FormatInt(service.versionID, 10)
	providerID := service.providerIDs[0]

	return []liveCase{
		{name: "movies-500", method: http.MethodGet, path: "/api/v1/movies", wantStatus: http.StatusInternalServerError},
		{name: "movie-500", method: http.MethodGet, path: "/api/v1/movies/{id}",
			pathValues: map[string]string{"id": movieID}, wantStatus: http.StatusInternalServerError},
		{name: "movie-versions-500", method: http.MethodGet, path: "/api/v1/movies/{id}/versions",
			pathValues: map[string]string{"id": movieID}, wantStatus: http.StatusInternalServerError},
		{name: "reprocess-500", method: http.MethodPost, path: "/api/v1/movies/{id}/reprocess",
			pathValues: map[string]string{"id": movieID}, wantStatus: http.StatusInternalServerError},
		{name: "version-500", method: http.MethodGet, path: "/api/v1/versions/{id}",
			pathValues: map[string]string{"id": versionID}, wantStatus: http.StatusInternalServerError},
		{name: "version-streams-500", method: http.MethodGet, path: "/api/v1/versions/{id}/streams",
			pathValues: map[string]string{"id": versionID}, wantStatus: http.StatusInternalServerError},
		{name: "search-500", method: http.MethodGet, path: "/api/v1/search",
			query: map[string]string{"q": "Shawshank"}, wantStatus: http.StatusInternalServerError},
		{name: "provider-states-500", method: http.MethodGet, path: "/api/v1/provider-states",
			wantStatus: http.StatusInternalServerError},
		{name: "provider-patch-500", method: http.MethodPatch, path: "/api/v1/providers/{id}",
			pathValues: map[string]string{"id": providerID}, body: `{"enabled":true}`,
			wantStatus: http.StatusInternalServerError},
		{name: "cover-500", method: http.MethodGet, path: "/api/v1/covers/{movie_id}",
			pathValues: map[string]string{"movie_id": movieID}, wantStatus: http.StatusInternalServerError},
		{name: "artwork-500", method: http.MethodGet, path: "/api/v1/artwork/{movie_id}/{type}",
			pathValues: map[string]string{"movie_id": movieID, "type": "logo"},
			wantStatus: http.StatusInternalServerError},
	}
}

// excludedResponse is one declared response that this check does not exercise.
//
// The reason is not optional and is not prose decoration: FR-008 makes a silent exclusion a
// failure, and the reason is what lets the next reader decide whether the exclusion is still
// justified.
type excludedResponse struct {
	method string
	path   string
	status string
	reason string
}

// excludedLiveResponses is the complete list of declared responses this check does not
// exercise. checkCoverageIsExplicit fails when a declared response is neither exercised
// nor listed here, and equally when an entry here no longer corresponds to a declared response.
var excludedLiveResponses = []excludedResponse{
	{
		method: http.MethodGet,
		path:   "/api/v1/providers",
		status: "500",
		reason: "registry.List answers entirely from memory and performs no I/O, so it cannot " +
			"fail once the registry exists. The only 500 path is a nil registry, which is a " +
			"programming error the production wiring cannot construct (cmd/api-gin/main.go " +
			"exits at startup if the registry cannot be built), so producing it would require " +
			"a router nobody runs.",
	},
	{
		method: http.MethodGet,
		path:   "/api/v1/providers/{id}",
		status: "500",
		reason: "registry.Get, like List, reads in-memory state and performs no I/O; the 500 is " +
			"reachable only through the nil-registry guard, which production wiring cannot " +
			"reach. Fabricating it would validate a handler the service never serves.",
	},
}

// knownContractDrift records the places where this repository's contract and its running
// service provably disagree.
//
// WHY a pinned table rather than a failing assertion: the disagreement is real, and hiding it
// would be worse than either fixing it or stating it. This cycle may not edit api/openapi.yaml
// or the handlers, so the finding is recorded here with its exact location and the two ways it
// could be resolved. The pin is checked in *both* directions — an unpinned violation fails the
// test, and a pin that stops being observed also fails it — so the finding cannot rot into a
// stale excuse.
type contractDrift struct {
	method       string
	path         string
	status       int
	instancePath string
	keyword      string
	reason       string
}

func (d contractDrift) key() string {
	return fmt.Sprintf("%s %s %d %s %s", d.method, d.path, d.status, d.instancePath, d.keyword)
}

// knownContractDrift records the places where this repository's contract and its running
// service provably disagree.
//
// WHY a pinned table rather than a failing assertion: a real disagreement should be neither
// hidden nor allowed to block unrelated work, so it is recorded with its exact location and the
// ways it could be resolved. The pin is checked in *both* directions - an unpinned violation
// fails the test, and a pin that stops being observed also fails it - so a finding cannot rot
// into a stale excuse.
//
// Currently empty: the one entry ever recorded here, origin_country being sent as null where the
// contract declares an array, has been fixed at the source (the handler now selects, parses and
// normalises the column), and the check now enforces that schema directly.
var knownContractDrift = []contractDrift{}

// TestEveryLiveResponseMatchesTheContract is SC-005.
//
// It runs against two service instances: one seeded and healthy, which produces the success,
// 400 and 404 responses, and one whose database has been closed, which produces the generic 500
// bodies. Coverage is accounted for across both, in one place, so no declared response can
// escape the check by living in the other group.
func TestEveryLiveResponseMatchesTheContract(t *testing.T) {
	document, validator := loadContractDocument(t)
	operations := operationsByRoute(t, document)
	exercised := map[string]bool{}
	ledger := newDriftLedger()

	service := newLiveService(t)
	runLiveCases(t, service, operations, validator, liveCases(service), exercised, ledger)

	// The fault instance is built the same way and seeded the same way, then loses its database
	// handle: every path parameter still names a row that exists, so each handler reaches its
	// SQL call and fails inside it, which is the only honest way to see respondInternalError's
	// body without inventing a handler no deployment runs.
	faulted := newLiveService(t)
	if err := faulted.database.Close(); err != nil {
		t.Fatalf("close the seeded database: %v", err)
	}
	runLiveCases(t, faulted, operations, validator, internalErrorCases(faulted), exercised, ledger)

	ledger.checkPins(t)
	checkCoverageIsExplicit(t, operations, exercised)
}

// runLiveCases issues every case and validates what came back.
func runLiveCases(t *testing.T, service *liveService, operations map[string]*apicontract.Operation,
	validator *apicontract.SchemaValidator, cases []liveCase, exercised map[string]bool, ledger *driftLedger) {
	t.Helper()

	for _, testCase := range cases {
		testCase := testCase
		t.Run(testCase.name, func(t *testing.T) {
			operation := lookUpOperation(t, operations, testCase.method, testCase.path)
			recorder := service.request(testCase.method,
				resolvePathTemplate(t, testCase.path, testCase.pathValues), testCase.query, testCase.body)

			if recorder.Code != testCase.wantStatus {
				t.Fatalf("%s answered %d, the contract declares %d for this scenario (body: %s)",
					operation, recorder.Code, testCase.wantStatus, strings.TrimSpace(recorder.Body.String()))
			}
			exercised[statusKey(testCase.method, testCase.path, recorder.Code)] = true

			violations := checkResponseAgainstContract(t, validator, operation, recorder)
			reportViolations(t, ledger, operation, recorder.Code, violations)
		})
	}
}

// TestDocumentedQueryDefaultsMatchObservedBehaviour covers the spec's edge case about query
// parameters with server-enforced defaults: the contract's promise must be the behaviour.
//
// Only the paging defaults are asserted, because they are the only documented defaults the
// response echoes. /api/v1/search documents a cap the body does not report, so it is verified
// by shape alone in the table above — that gap is a fact about the contract, not a skipped
// check.
func TestDocumentedQueryDefaultsMatchObservedBehaviour(t *testing.T) {
	service := newLiveService(t)
	document, _ := loadContractDocument(t)
	operations := operationsByRoute(t, document)

	operation := lookUpOperation(t, operations, http.MethodGet, "/api/v1/movies")
	parameters, err := operation.Parameters()
	if err != nil {
		t.Fatalf("read %s parameters: %v", operation, err)
	}

	declared := map[string]float64{}
	for _, parameter := range parameters {
		if parameter.In != "query" {
			continue
		}
		defaultValue, has := parameter.Schema["default"]
		if !has {
			continue
		}
		number, ok := asFloatValue(defaultValue)
		if !ok {
			t.Fatalf("the contract declares the default %v for %q, which is not a number",
				defaultValue, parameter.Name)
		}
		declared[parameter.Name] = number
	}
	if len(declared) == 0 {
		t.Fatal("the contract declares no numeric query defaults for this operation, so there " +
			"is nothing to compare against behaviour")
	}

	type page struct {
		Limit  json.Number `json:"limit"`
		Offset json.Number `json:"offset"`
	}

	assertDefaults := func(name string, query map[string]string) page {
		t.Helper()
		recorder := service.request(http.MethodGet, "/api/v1/movies", query, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: GET /api/v1/movies answered %d (body: %s)", name, recorder.Code, recorder.Body.String())
		}
		var body page
		decodeJSON(t, recorder, &body)
		return body
	}

	observed := assertDefaults("no query parameters", nil)
	if limit, ok := asFloatValue(observed.Limit); !ok || limit != declared["limit"] {
		t.Errorf("the contract documents limit=%v when the parameter is absent, the service "+
			"applied %v", declared["limit"], observed.Limit)
	}
	if offset, ok := asFloatValue(observed.Offset); !ok || offset != declared["offset"] {
		t.Errorf("the contract documents offset=%v when the parameter is absent, the service "+
			"applied %v", declared["offset"], observed.Offset)
	}

	// The documented clamp: "Values <= 0 (including an absent value) fall back to 50", and
	// "Negative values are clamped to 0". Asserting only the absent case would leave the
	// documented clamp unverified.
	clamped := assertDefaults("limit=0 and offset=-5", map[string]string{"limit": "0", "offset": "-5"})
	if limit, ok := asFloatValue(clamped.Limit); !ok || limit != declared["limit"] {
		t.Errorf("the contract documents limit=%v for a limit of 0, the service applied %v",
			declared["limit"], clamped.Limit)
	}
	if offset, ok := asFloatValue(clamped.Offset); !ok || offset != declared["offset"] {
		t.Errorf("the contract documents offset=%v for a negative offset, the service applied %v",
			declared["offset"], clamped.Offset)
	}
}

// ---------------------------------------------------------------------------
// Response validation
// ---------------------------------------------------------------------------

// checkResponseAgainstContract validates a recorded response against the declaration for its
// status code and returns the body's schema violations.
//
// The status is validated before the body: an operation that answers a status the document does
// not declare has already broken every generated client's error handling, and there is no
// schema to check that body against.
func checkResponseAgainstContract(t *testing.T, validator *apicontract.SchemaValidator,
	operation *apicontract.Operation, recorder *httptest.ResponseRecorder) []apicontract.Violation {
	t.Helper()

	status := strconv.Itoa(recorder.Code)
	response, declared, err := operation.Response(status)
	if err != nil {
		t.Fatalf("read the contract's %s response for %s: %v", status, operation, err)
	}
	if !declared {
		statuses, err := operation.Statuses()
		if err != nil {
			t.Fatalf("read %s status codes: %v", operation, err)
		}
		t.Fatalf("%s answered %d, which the contract does not declare for it (declared: %v); "+
			"the body was %s", operation, recorder.Code, statuses,
			strings.TrimSpace(recorder.Body.String()))
	}

	mediaTypes := response.MediaTypes()
	if len(mediaTypes) == 0 {
		if recorder.Body.Len() != 0 {
			t.Errorf("%s declares no body for %s but the service sent %d bytes",
				operation, status, recorder.Body.Len())
		}
		return nil
	}

	contentType := recorder.Header().Get("Content-Type")
	mediaType := normaliseMediaType(contentType)
	if !containsString(mediaTypes, mediaType) {
		t.Errorf("%s declares only %v for %s, the service answered with Content-Type %q",
			operation, mediaTypes, status, contentType)
		return nil
	}

	if !response.DeclaresJSON() {
		// The contract declares an image. Validating it as bytes and content type is the only
		// check that means anything: the schema's `format: binary` describes an entity body,
		// not a JSON value.
		checkBinaryBody(t, operation, status, mediaType, recorder.Body.Bytes())
		return nil
	}

	schema, hasJSONSchema := response.JSONSchema()
	if !hasJSONSchema || schema == nil {
		t.Errorf("%s declares a JSON body for %s but no schema, so a client has nothing to "+
			"generate its types from", operation, status)
		return nil
	}

	decoder := json.NewDecoder(bytes.NewReader(recorder.Body.Bytes()))
	decoder.UseNumber()
	var instance any
	if err := decoder.Decode(&instance); err != nil {
		t.Fatalf("%s declares a JSON body for %s, the service sent %q: %v",
			operation, status, truncateForMessage(recorder.Body.String()), err)
	}

	violations, err := validator.Validate(instance, schema)
	if err != nil {
		// A schema this validator cannot check is a failure of the check, not a pass: reporting
		// "no violations" would claim the body was verified when the schema was not understood.
		t.Fatalf("cannot validate %s %s against the contract: %v", operation, status, err)
	}
	if len(violations) == 0 {
		t.Logf("%s validated against the contract", operation)
	}
	return violations
}

// checkBinaryBody asserts that an image response really is the declared image type.
//
// A non-empty body would satisfy "something was returned" while proving nothing about the media
// type — and this endpoint family exists precisely because its content type is derived by the
// server rather than chosen by the client.
func checkBinaryBody(t *testing.T, operation *apicontract.Operation, status, mediaType string, body []byte) {
	t.Helper()

	if len(body) == 0 {
		t.Errorf("%s declared %s for %s, the service sent an empty body", operation, mediaType, status)
		return
	}

	switch mediaType {
	case "image/png":
		if !bytes.HasPrefix(body, pngBytes[:8]) {
			t.Errorf("%s declared %s but the body does not start with the PNG signature: %x",
				operation, mediaType, body[:min(len(body), 8)])
			return
		}
	case "image/jpeg":
		if !bytes.HasPrefix(body, []byte{0xff, 0xd8, 0xff}) {
			t.Errorf("%s declared %s but the body does not start with the JPEG signature: %x",
				operation, mediaType, body[:min(len(body), 3)])
			return
		}
	case "image/webp":
		if len(body) < 12 || string(body[0:4]) != "RIFF" || string(body[8:12]) != "WEBP" {
			t.Errorf("%s declared %s but the body is not a WebP container", operation, mediaType)
			return
		}
	default:
		t.Errorf("%s declared the media type %q, which this check does not know how to verify "+
			"as binary; teach it rather than accepting the body unverified", operation, mediaType)
		return
	}
	t.Logf("%s returned %s bytes of %s", operation, strconv.Itoa(len(body)), mediaType)
}

// ---------------------------------------------------------------------------
// Pinned disagreements
// ---------------------------------------------------------------------------

// driftLedger records which pins were observed, so a pin whose disagreement has been fixed is
// reported instead of remaining in the table as a stale excuse.
type driftLedger struct {
	seen map[string]bool
}

func newDriftLedger() *driftLedger {
	return &driftLedger{seen: map[string]bool{}}
}

// reportViolations fails on every violation that is not pinned, and records the pinned ones.
func reportViolations(t *testing.T, ledger *driftLedger, operation *apicontract.Operation,
	status int, violations []apicontract.Violation) {
	t.Helper()

	for _, violation := range violations {
		pin, found := pinFor(operation, status, violation)
		if !found {
			t.Errorf("%s %d does not match the contract — %s\nEither the service changed a "+
				"shape the contract still promises, or the contract was not updated with the "+
				"change. Both break generated clients.", operation, status, violation)
			continue
		}
		ledger.seen[pin.key()] = true
		t.Logf("known, pinned disagreement (see knownContractDrift): %s %d — %s",
			operation, status, violation)
	}
}

// checkPins fails on a pin that no longer describes an observed disagreement.
func (l *driftLedger) checkPins(t *testing.T) {
	t.Helper()

	for _, pin := range knownContractDrift {
		if l.seen[pin.key()] {
			continue
		}
		t.Errorf("the pinned contract disagreement %s %d %q/%q was not observed. Either it "+
			"has been fixed — in which case delete the pin from knownContractDrift and let the "+
			"check enforce the schema directly — or the scenario that produced it is no longer "+
			"exercised, which is a silent skip.\nPinned reason was: %s",
			pin.method+" "+pin.path, pin.status, pin.instancePath, pin.keyword, pin.reason)
	}
}

// pinFor finds the pin that describes one violation.
func pinFor(operation *apicontract.Operation, status int, violation apicontract.Violation) (contractDrift, bool) {
	for _, pin := range knownContractDrift {
		if pin.method != operation.Method || pin.path != operation.Path || pin.status != status {
			continue
		}
		if pin.instancePath != violation.InstancePath || pin.keyword != violation.Keyword {
			continue
		}
		return pin, true
	}
	return contractDrift{}, false
}

// ---------------------------------------------------------------------------
// Coverage of the checks themselves
// ---------------------------------------------------------------------------

// checkCoverageIsExplicit proves the check covered the whole contract.
//
// It is the assertion that makes "every endpoint is validated" a fact rather than a claim: an
// operation or status code that no case exercised and no exclusion explains is a silent skip,
// and FR-008 says a silent skip is a failure.
func checkCoverageIsExplicit(t *testing.T, operations map[string]*apicontract.Operation, exercised map[string]bool) {
	t.Helper()

	if len(operations) == 0 {
		t.Fatal("the contract declares no operations, so this check proved nothing")
	}

	excluded := map[string]excludedResponse{}
	for _, entry := range excludedLiveResponses {
		if strings.TrimSpace(entry.reason) == "" {
			t.Errorf("the exclusion of %s %s %s has no reason; an unexplained exclusion is a "+
				"silent skip", entry.method, entry.path, entry.status)
		}

		// An exclusion must name a response the contract actually declares: a typo here would
		// excuse nothing while looking like it excused something.
		operation, found := operations[routeKey(entry.method, entry.path)]
		if !found {
			t.Errorf("excludedLiveResponses names %s %s %s, but the contract declares no such "+
				"operation", entry.method, entry.path, entry.status)
			continue
		}
		statuses, err := operation.Statuses()
		if err != nil {
			t.Fatalf("read %s status codes: %v", operation, err)
		}
		if !containsString(statuses, entry.status) {
			t.Errorf("excludedLiveResponses excuses %s %s %s, but the contract declares only %v "+
				"for it", entry.method, entry.path, entry.status, statuses)
			continue
		}
		excluded[statusKey(entry.method, entry.path, statusFromString(t, entry.status))] = entry
	}

	for _, operation := range operations {
		statuses, err := operation.Statuses()
		if err != nil {
			t.Fatalf("read %s status codes: %v", operation, err)
		}
		for _, status := range statuses {
			coverKey := statusKey(operation.Method, operation.Path, statusFromString(t, status))
			if exercised[coverKey] {
				if _, alsoExcluded := excluded[coverKey]; alsoExcluded {
					t.Errorf("%s %s is both exercised and listed in excludedLiveResponses; the "+
						"exclusion is stale", operation, status)
				}
				continue
			}
			if _, isExcluded := excluded[coverKey]; isExcluded {
				continue
			}
			t.Errorf("%s declares %s, which no case exercised and no exclusion explains. "+
				"Every declared response must be validated or listed with a reason (FR-008).",
				operation, status)
		}
	}
}

// ---------------------------------------------------------------------------
// Small helpers shared with the other contract tests
// ---------------------------------------------------------------------------

// operationsByRoute indexes the contract's operations by "METHOD /path".
func operationsByRoute(t *testing.T, document *apicontract.Document) map[string]*apicontract.Operation {
	t.Helper()

	operations, err := document.Operations()
	if err != nil {
		t.Fatalf("read the contract's operations: %v", err)
	}
	index := make(map[string]*apicontract.Operation, len(operations))
	for _, operation := range operations {
		index[routeKey(operation.Method, operation.Path)] = operation
	}
	return index
}

// lookUpOperation returns the declared operation for a route, failing when the contract does
// not declare it — a case written against a path the contract does not describe would test
// nothing.
func lookUpOperation(t *testing.T, operations map[string]*apicontract.Operation,
	method, path string) *apicontract.Operation {
	t.Helper()

	operation, found := operations[routeKey(method, path)]
	if !found {
		t.Fatalf("the contract does not declare %s %s, so this case cannot validate anything "+
			"against it", method, path)
	}
	return operation
}

// resolvePathTemplate substitutes a case's path values into a contract path template.
//
// Both directions are checked: a placeholder left unfilled would request a literal "{id}" (and
// a 404 that means nothing), and a supplied value the template does not use would mean the case
// is not testing the scenario it claims.
func resolvePathTemplate(t *testing.T, template string, values map[string]string) string {
	t.Helper()

	path := template
	used := map[string]bool{}
	for name, value := range values {
		placeholder := "{" + name + "}"
		if strings.Contains(template, placeholder) {
			used[name] = true
		}
		path = strings.ReplaceAll(path, placeholder, value)
	}
	if strings.ContainsAny(path, "{}") {
		t.Fatalf("the path %q still contains a placeholder after substituting %v", path, values)
	}
	for name := range values {
		if !used[name] {
			t.Fatalf("the case supplies %q, which the path template %q does not declare; the "+
				"value would have no effect on the request", name, template)
		}
	}
	return path
}

func routeKey(method, path string) string { return method + " " + path }

func statusKey(method, path string, status int) string {
	return fmt.Sprintf("%s %s %d", method, path, status)
}

func statusFromString(t *testing.T, status string) int {
	t.Helper()
	code, err := strconv.Atoi(status)
	if err != nil {
		t.Fatalf("the status %q is not a number", status)
	}
	return code
}

func normaliseMediaType(contentType string) string {
	return strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// asFloatValue reads a number from either side of the contract: YAML gives int or float64,
// JSON gives json.Number.
func asFloatValue(value any) (float64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case float64:
		return number, true
	}
	return 0, false
}

func truncateForMessage(text string) string {
	const limit = 200
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "..."
}
