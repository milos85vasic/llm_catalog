// Plugin authoring commands: scaffold a provider, verify one by socket path.
//
// Why these live in this binary rather than in pkg/plugin: the whole point of the socket
// protocol is that a provider author does not have this repository as a dependency. They get
// a scaffolded program in their own language, a command that holds it to the protocol, and a
// named reason for every rule it breaks. Reading our Go source is never required, which is
// why the generated skeletons are complete working programs and not templates full of TODOs:
// a skeleton that does not run teaches the wrong shape and hides the framing rules that are
// the only genuinely new information in this protocol.
//
// verify is the other half of scaffolding. It drives the same checks pkg/plugin's conformance
// suite defines, over the wire, and reports one named PASS/FAIL line per rule, so a failure
// reads "RejectsUnknownMethod: expected error code unknown_method, got a result" instead of
// "conformance failed". A provider that passes here is one the catalogue can call.

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"llm-catalog/pkg/plugin"
	"llm-catalog/pkg/provider"
)

// Sample catalogue facts shared by the generated skeletons and the default verify fixtures.
//
// They must agree: the round trip `scaffold` then `verify` is the first thing a new author
// does, and it has to pass without flags. A real provider overrides these with --query,
// --known-tmdb and friends, because only its author knows a title it can resolve.
const (
	sampleSearchTitle  = "the matrix"
	sampleMissingTitle = "no such film in this catalogue"
	sampleKnownTMDB    = 603
	sampleMissingTMDB  = 999999
)

// sampleFixtures are the conformance inputs that match the generated sample catalogue.
func sampleFixtures() plugin.Fixtures {
	return plugin.Fixtures{
		SearchQuery:  provider.Query{Title: sampleSearchTitle},
		KnownRef:     provider.Ref{TMDBID: sampleKnownTMDB},
		MissingRef:   provider.Ref{TMDBID: sampleMissingTMDB},
		MissingQuery: provider.Query{Title: sampleMissingTitle},
	}
}

// runPlugin dispatches `catalog plugin <subcommand>`.
func runPlugin(args []string) {
	if len(args) == 0 {
		printPluginUsage()
		os.Exit(1)
	}

	switch args[0] {
	case "verify":
		runPluginVerify(args[1:])
	case "scaffold":
		runPluginScaffold(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown plugin subcommand %q\n\n", args[0])
		printPluginUsage()
		os.Exit(1)
	}
}

func printPluginUsage() {
	fmt.Fprintln(os.Stderr, "Usage: catalog plugin <subcommand>")
	fmt.Fprintln(os.Stderr)
	fmt.Fprintln(os.Stderr, "Subcommands:")
	fmt.Fprintln(os.Stderr, "  verify   --socket <path>              Run the conformance suite against a live provider")
	fmt.Fprintln(os.Stderr, "  scaffold <dir> [--language go|python] Write a runnable provider skeleton")
}

// runPluginVerify checks a running provider over its Unix socket.
//
// The fixture flags exist because the suite cannot invent them: a search query that matches
// and a ref that does not are facts only the provider's author knows. The defaults describe
// the scaffolded sample catalogue so a freshly generated provider verifies with no flags.
func runPluginVerify(args []string) {
	fs := flag.NewFlagSet("plugin verify", flag.ExitOnError)
	socket := fs.String("socket", "", "path of the running provider's Unix socket")
	timeout := fs.Duration("timeout", plugin.DefaultTimeout, "budget for each call to the provider")
	query := fs.String("query", sampleSearchTitle, "a title the provider can find")
	knownTMDB := fs.Int("known-tmdb", sampleKnownTMDB, "TMDB id the provider can resolve through details")
	knownIMDB := fs.String("known-imdb", "", "IMDb id the provider can resolve (alternative to --known-tmdb)")
	knownTitle := fs.String("known-title", "", "exact title the provider can resolve (alternative to the ids)")
	missingTMDB := fs.Int("missing-tmdb", sampleMissingTMDB, "TMDB id the provider must not know")
	missingQuery := fs.String("missing-query", sampleMissingTitle, "a title the provider must return nothing for")
	if err := fs.Parse(args); err != nil {
		os.Exit(1)
	}
	if strings.TrimSpace(*socket) == "" {
		fmt.Fprintln(os.Stderr, "plugin verify requires --socket <path>")
		os.Exit(1)
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "plugin verify takes no positional arguments, got %q\n", fs.Arg(0))
		os.Exit(1)
	}

	fixtures := plugin.Fixtures{
		SearchQuery:  provider.Query{Title: *query},
		KnownRef:     provider.Ref{TMDBID: *knownTMDB, IMDbID: *knownIMDB, Title: *knownTitle},
		MissingRef:   provider.Ref{TMDBID: *missingTMDB},
		MissingQuery: provider.Query{Title: *missingQuery},
	}
	if problem := fixturesProblem(fixtures); problem != "" {
		fmt.Fprintf(os.Stderr, "plugin verify: %s\n", problem)
		os.Exit(1)
	}

	report := verifyProvider(*socket, *timeout, fixtures)
	printPluginReport(os.Stdout, report)
	if !report.OK() {
		os.Exit(1)
	}
}

// fixturesProblem names a fixture that would make the run meaningless.
//
// pkg/plugin validates the same four anchors, but its check is unexported and its failure
// message would arrive after a socket has already been dialled. Refusing here keeps an
// incomplete run from being mistaken for a provider defect.
func fixturesProblem(fx plugin.Fixtures) string {
	switch {
	case !queryIdentifies(fx.SearchQuery):
		return "--query must name a title or an id the provider can find"
	case !refIdentifies(fx.KnownRef):
		return "--known-tmdb, --known-imdb or --known-title is required"
	case !refIdentifies(fx.MissingRef):
		return "--missing-tmdb must name a film the provider cannot resolve, or the not-found rule cannot be tested"
	case !queryIdentifies(fx.MissingQuery):
		return "--missing-query must be a query the provider cannot answer"
	}
	return ""
}

func queryIdentifies(q provider.Query) bool {
	return strings.TrimSpace(q.Title) != "" || q.TMDBID != 0 || q.IMDbID != ""
}

func refIdentifies(r provider.Ref) bool {
	return r.TMDBID != 0 || r.IMDbID != "" || strings.TrimSpace(r.Title) != ""
}

// pluginCheck is one rule's outcome. Detail carries either the failure, worded so an author
// can act on it, or a short note about what passed.
type pluginCheck struct {
	Name   string
	Passed bool
	Detail string
}

// pluginReport is everything one verify run learned.
type pluginReport struct {
	Socket   string
	Identity string
	Declared []string
	Checks   []pluginCheck
}

// OK reports whether every check passed, which is the command's exit status.
func (r pluginReport) OK() bool {
	for _, c := range r.Checks {
		if !c.Passed {
			return false
		}
	}
	return len(r.Checks) > 0
}

// Failed returns the names of the rules that did not pass, for a one-line summary.
func (r pluginReport) Failed() []string {
	var names []string
	for _, c := range r.Checks {
		if !c.Passed {
			names = append(names, c.Name)
		}
	}
	return names
}

// Check returns one named check, so a caller can assert on the rule it cares about.
func (r pluginReport) Check(name string) (pluginCheck, bool) {
	for _, c := range r.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return pluginCheck{}, false
}

// printPluginReport writes the human-facing report: one line per rule, then a summary.
//
// Per-rule lines come first and the summary last because the failure text is the useful part;
// a summary printed first would scroll the reasons away in a short terminal.
func printPluginReport(w io.Writer, r pluginReport) {
	fmt.Fprintf(w, "verify %s\n", r.Socket)
	if r.Identity != "" {
		fmt.Fprintf(w, "provider: %s\n", r.Identity)
	}
	if len(r.Declared) > 0 {
		fmt.Fprintf(w, "declared capabilities: %s\n", strings.Join(r.Declared, ", "))
	}
	fmt.Fprintln(w)

	for _, c := range r.Checks {
		status := "PASS"
		if !c.Passed {
			status = "FAIL"
		}
		if c.Detail == "" {
			fmt.Fprintf(w, "%s %s\n", status, c.Name)
			continue
		}
		fmt.Fprintf(w, "%s %-26s %s\n", status, c.Name, c.Detail)
	}

	passed := len(r.Checks) - len(r.Failed())
	fmt.Fprintln(w)
	if r.OK() {
		fmt.Fprintf(w, "%d checks, all passed\n", len(r.Checks))
		return
	}
	fmt.Fprintf(w, "%d checks, %d passed, %d failed: %s\n",
		len(r.Checks), passed, len(r.Failed()), strings.Join(r.Failed(), ", "))
}

// pluginVerifier runs the conformance rules against one live socket.
//
// It speaks the protocol directly rather than through plugin.Client because verify is about
// the provider's side of the wire: a raw exchange is the only way to observe an id echo, an
// accepted oversized line, or the exact error code an unknown method produced. The wire types
// come from pkg/plugin so this runner cannot drift from the published contract.
type pluginVerifier struct {
	socket   string
	timeout  time.Duration
	fixtures plugin.Fixtures

	identity string
	declared []string
	manifest *plugin.Manifest
	checks   []pluginCheck
}

// verifyProvider runs every rule and returns the report. It never calls os.Exit, so tests can
// exercise exactly what the command does.
func verifyProvider(socket string, timeout time.Duration, fixtures plugin.Fixtures) pluginReport {
	if timeout <= 0 {
		timeout = plugin.DefaultTimeout
	}
	v := &pluginVerifier{socket: socket, timeout: timeout, fixtures: fixtures}

	// Manifest first: it names the identity and the capabilities every later rule needs.
	v.runCheck("ManifestIsValid", v.checkManifest)
	v.runCheck("EchoesRequestID", v.checkEchoesRequestID)
	v.runCheck("HealthIsActionable", v.checkHealth)
	v.runCheck("SearchFindsCandidates", v.checkSearch)
	v.runCheck("DetailsResolvesKnownRef", v.checkDetails)
	v.runCheck("NotFoundIsHealthy", v.checkNotFoundIsHealthy)
	v.runCheck("RejectsUnknownMethod", v.checkRejectsUnknownMethod)
	v.runCheck("RejectsMalformedParams", v.checkRejectsMalformedParams)
	v.runCheck("RejectsForeignProtocol", v.checkRejectsForeignProtocol)
	v.runCheck("RejectsOversizedLine", v.checkRejectsOversizedLine)

	return pluginReport{
		Socket:   socket,
		Identity: v.identity,
		Declared: v.declared,
		Checks:   v.checks,
	}
}

// runCheck executes one rule and records its outcome.
//
// A panicking check is recorded as a failure rather than crashing the command: a hostile or
// very broken provider must still produce a report that says which rule could not be
// evaluated.
func (v *pluginVerifier) runCheck(name string, fn func() (string, error)) {
	detail, err := safely(fn)
	if err != nil {
		v.checks = append(v.checks, pluginCheck{Name: name, Passed: false, Detail: err.Error()})
		return
	}
	v.checks = append(v.checks, pluginCheck{Name: name, Passed: true, Detail: detail})
}

func safely(fn func() (string, error)) (detail string, err error) {
	defer func() {
		if p := recover(); p != nil {
			detail, err = "", fmt.Errorf("check crashed: %v", p)
		}
	}()
	return fn()
}

// dial opens one connection with the per-call deadline already applied.
//
// Every rule opens its own connection because the protocol allows a peer to close one after a
// violation; sharing a stream would let one broken exchange poison the next rule's verdict.
func (v *pluginVerifier) dial() (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), v.timeout)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", v.socket)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", v.socket, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("set deadline on %s: %w", v.socket, err)
		}
	}
	return conn, nil
}

// exchange writes one payload and reads one response line, refusing an over-cap answer.
//
// The bound is enforced here as well as by the provider: a provider that answers with a huge
// line is itself a violation, and buffering it would make verify the vulnerable side.
func (v *pluginVerifier) exchange(payload []byte) ([]byte, error) {
	conn, err := v.dial()
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if _, err := conn.Write(payload); err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}
	line, err := readBoundedLine(bufio.NewReader(conn), plugin.MaxLineBytes)
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	return line, nil
}

// call performs one request and returns the decoded response, naming a broken envelope as the
// specific violation it is: a mismatched id, both result and error, or neither.
func (v *pluginVerifier) call(req plugin.Request) (plugin.Response, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return plugin.Response{}, fmt.Errorf("encode %s request: %w", req.Method, err)
	}
	raw, err := v.exchange(append(payload, '\n'))
	if err != nil {
		return plugin.Response{}, fmt.Errorf("%s: %w", methodName(req), err)
	}

	var resp plugin.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return plugin.Response{}, fmt.Errorf("%s: response is not JSON: %v (line %.120q)", methodName(req), err, raw)
	}
	switch {
	case resp.ID != req.ID:
		return plugin.Response{}, fmt.Errorf("%s: response id %d does not echo request id %d", methodName(req), resp.ID, req.ID)
	case resp.Error != nil && len(resp.Result) > 0:
		return plugin.Response{}, fmt.Errorf("%s: response carries both result and error", methodName(req))
	case resp.Error == nil && len(resp.Result) == 0:
		return plugin.Response{}, fmt.Errorf("%s: response carries neither result nor error", methodName(req))
	}
	return resp, nil
}

// methodName keeps error text readable when a rule intentionally sends no method.
func methodName(req plugin.Request) string {
	if req.Method == "" {
		return "(no method)"
	}
	return req.Method
}

// result decodes a successful response body, rejecting an error response.
func result(resp plugin.Response, dst any) error {
	if resp.Error != nil {
		return fmt.Errorf("expected a result, got error %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if err := json.Unmarshal(resp.Result, dst); err != nil {
		return fmt.Errorf("result does not decode: %v (body %.120q)", err, resp.Result)
	}
	return nil
}

// wantCode requires one specific error code.
//
// The message names the expected code in every branch, including "got a result": the useful
// part of a failure here is which rule the provider missed and what it answered instead.
func wantCode(what string, resp plugin.Response, want string) error {
	if resp.Error == nil {
		return fmt.Errorf("%s: expected error code %q, got a result: %.120s", what, want, resp.Result)
	}
	if resp.Error.Code == "" {
		return fmt.Errorf("%s: expected error code %q, got an error with no code (%s)", what, want, resp.Error.Message)
	}
	if resp.Error.Code != want {
		return fmt.Errorf("%s: expected error code %q, got %q (%s)", what, want, resp.Error.Code, resp.Error.Message)
	}
	if strings.TrimSpace(resp.Error.Message) == "" {
		return fmt.Errorf("%s: error code %q carries no message, so a human cannot act on it", what, want)
	}
	return nil
}

// checkManifest is the gate: without a manifest the catalogue cannot even name the provider.
func (v *pluginVerifier) checkManifest() (string, error) {
	resp, err := v.call(plugin.Request{Protocol: plugin.ProtocolVersion, ID: 1, Method: plugin.MethodDescribe})
	if err != nil {
		return "", err
	}
	var manifest plugin.Manifest
	if err := result(resp, &manifest); err != nil {
		return "", fmt.Errorf("describe: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return "", err
	}

	v.manifest = &manifest
	v.declared = manifest.Capabilities
	v.identity = fmt.Sprintf("%s v%s (kind %s, id %q)", manifest.Name, manifest.Version, manifest.Kind, manifest.ID)

	detail := fmt.Sprintf("%s %s", manifest.ID, manifest.Version)
	if len(manifest.Capabilities) == 0 {
		detail += ", declares no capabilities"
	}
	return detail, nil
}

// checkEchoesRequestID proves the response belongs to the request.
//
// Two unrelated ids are used on two connections: a provider that hardcodes an id, or answers
// one line late, echoes neither. That is the failure this catches, and it is why the two ids
// are not consecutive from 1.
func (v *pluginVerifier) checkEchoesRequestID() (string, error) {
	ids := []uint64{4242, 4243}
	for _, id := range ids {
		if _, err := v.call(plugin.Request{Protocol: plugin.ProtocolVersion, ID: id, Method: plugin.MethodDescribe}); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("ids %d and %d echoed unchanged", ids[0], ids[1]), nil
}

// checkHealth requires a state this catalogue understands, and a reason when it is unusable.
func (v *pluginVerifier) checkHealth() (string, error) {
	resp, err := v.call(plugin.Request{Protocol: plugin.ProtocolVersion, ID: 2, Method: plugin.MethodHealth})
	if err != nil {
		return "", err
	}
	var health plugin.HealthResult
	if err := result(resp, &health); err != nil {
		return "", fmt.Errorf("health: %w", err)
	}

	state := provider.HealthState(health.State)
	switch {
	case state.Valid():
	default:
		return "", fmt.Errorf("health state %q is not one this catalogue understands "+
			"(want healthy, degraded, cooling_down, auth_failed, disabled or unknown)", health.State)
	}
	if !(provider.Health{State: state}).Usable() && strings.TrimSpace(health.Reason) == "" {
		return "", fmt.Errorf("health state %q is not usable but gives no reason", health.State)
	}
	if health.RetryAfter != "" {
		if _, err := time.Parse(time.RFC3339, health.RetryAfter); err != nil {
			return "", fmt.Errorf("health retry_after %q is not RFC 3339: %v", health.RetryAfter, err)
		}
	}

	detail := health.State
	if strings.TrimSpace(health.Reason) != "" {
		detail += ": " + health.Reason
	}
	return detail, nil
}

// searchCandidates performs one search, mapping the definitive not_found answer onto an empty
// list exactly as the catalogue's client does. Treating it as an error here would fail a
// provider for giving an honest answer.
func (v *pluginVerifier) searchCandidates(q provider.Query) ([]plugin.CandidateDTO, error) {
	params, err := json.Marshal(plugin.SearchParams{Query: queryDTO(q)})
	if err != nil {
		return nil, fmt.Errorf("encode search params: %w", err)
	}
	resp, err := v.call(plugin.Request{
		Protocol: plugin.ProtocolVersion,
		ID:       3,
		Method:   plugin.MethodSearch,
		Params:   params,
	})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		if resp.Error.Code == plugin.CodeNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("search %s: error %s: %s", describeQuery(q), resp.Error.Code, resp.Error.Message)
	}
	var out plugin.SearchResult
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		return nil, fmt.Errorf("search %s: result does not decode: %v (body %.120q)", describeQuery(q), err, resp.Result)
	}
	return out.Candidates, nil
}

// checkSearch requires a real match for the fixture query and an honest empty answer for a
// query the provider cannot know.
func (v *pluginVerifier) checkSearch() (string, error) {
	candidates, err := v.searchCandidates(v.fixtures.SearchQuery)
	if err != nil {
		return "", err
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("search %s returned no candidates, but the fixture promises a match",
			describeQuery(v.fixtures.SearchQuery))
	}
	providerID := ""
	if v.manifest != nil {
		providerID = v.manifest.ID
	}
	for i, candidate := range candidates {
		if strings.TrimSpace(candidate.Title) == "" {
			return "", fmt.Errorf("candidate %d has no title, so it cannot be matched", i)
		}
		if candidate.ProviderID != "" && providerID != "" && candidate.ProviderID != providerID {
			return "", fmt.Errorf("candidate %d attributes itself to %q but the manifest id is %q",
				i, candidate.ProviderID, providerID)
		}
	}

	empty, err := v.searchCandidates(v.fixtures.MissingQuery)
	if err != nil {
		return "", fmt.Errorf("an unanswerable query must return no candidates, not an error: %w", err)
	}
	if len(empty) != 0 {
		return "", fmt.Errorf("an unanswerable query returned %d candidates, want none", len(empty))
	}

	return fmt.Sprintf("%d candidate(s) for %s, none for %s",
		len(candidates), describeQuery(v.fixtures.SearchQuery), describeQuery(v.fixtures.MissingQuery)), nil
}

// details performs one details call, mapping not_found onto no record and no error.
func (v *pluginVerifier) details(ref provider.Ref) (*plugin.RecordDTO, error) {
	params, err := json.Marshal(plugin.RefParams{Ref: refDTO(ref)})
	if err != nil {
		return nil, fmt.Errorf("encode details params: %w", err)
	}
	resp, err := v.call(plugin.Request{
		Protocol: plugin.ProtocolVersion,
		ID:       4,
		Method:   plugin.MethodDetails,
		Params:   params,
	})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		if resp.Error.Code == plugin.CodeNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("details %s: error %s: %s", describeRef(ref), resp.Error.Code, resp.Error.Message)
	}
	var out plugin.DetailsResult
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		return nil, fmt.Errorf("details %s: result does not decode: %v (body %.120q)", describeRef(ref), err, resp.Result)
	}
	return &out.Record, nil
}

// checkDetails requires a resolved record for the known ref.
func (v *pluginVerifier) checkDetails() (string, error) {
	record, err := v.details(v.fixtures.KnownRef)
	if err != nil {
		return "", err
	}
	if record == nil {
		return "", fmt.Errorf("details %s answered not_found, but the fixture promises a record",
			describeRef(v.fixtures.KnownRef))
	}
	if strings.TrimSpace(record.Title) == "" {
		return "", fmt.Errorf("details %s returned a record with no title", describeRef(v.fixtures.KnownRef))
	}
	if want := v.fixtures.KnownRef.TMDBID; want != 0 && record.TMDBID != 0 && record.TMDBID != want {
		return "", fmt.Errorf("details of tmdb_id=%d returned a record for tmdb_id=%d", want, record.TMDBID)
	}
	return fmt.Sprintf("%s (%d)", record.Title, record.Year), nil
}

// checkNotFoundIsHealthy requires the definitive not_found code, not a failure that a caller
// would retry: "I do not know this film" is an answer.
func (v *pluginVerifier) checkNotFoundIsHealthy() (string, error) {
	params, err := json.Marshal(plugin.RefParams{Ref: refDTO(v.fixtures.MissingRef)})
	if err != nil {
		return "", fmt.Errorf("encode details params: %w", err)
	}
	resp, err := v.call(plugin.Request{
		Protocol: plugin.ProtocolVersion,
		ID:       5,
		Method:   plugin.MethodDetails,
		Params:   params,
	})
	if err != nil {
		return "", err
	}
	if err := wantCode("details "+describeRef(v.fixtures.MissingRef), resp, plugin.CodeNotFound); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s answered %s", describeRef(v.fixtures.MissingRef), plugin.CodeNotFound), nil
}

// checkRejectsUnknownMethod requires unknown_method rather than a result or a vague failure.
func (v *pluginVerifier) checkRejectsUnknownMethod() (string, error) {
	const unknown = "definitely.not.a.method"
	resp, err := v.call(plugin.Request{Protocol: plugin.ProtocolVersion, ID: 21, Method: unknown})
	if err != nil {
		return "", err
	}
	if err := wantCode("method "+unknown, resp, plugin.CodeUnknownMethod); err != nil {
		return "", err
	}
	return fmt.Sprintf("answered %s", plugin.CodeUnknownMethod), nil
}

// checkRejectsMalformedParams requires invalid_request for each documented malformation.
//
// Every case is named in its failure so an author knows which shape their decoder accepted:
// a decoder that quietly ignores a wrong type is the difference between a provider that
// answers nothing and one that matches the wrong film.
func (v *pluginVerifier) checkRejectsMalformedParams() (string, error) {
	cases := []struct {
		name   string
		method string
		id     uint64
		params string
	}{
		{name: "search with a non-string title", method: plugin.MethodSearch, id: 31, params: `{"query":{"title":42}}`},
		{name: "details with a string params body", method: plugin.MethodDetails, id: 32, params: `"not-an-object"`},
		{name: "details with an empty ref", method: plugin.MethodDetails, id: 33, params: `{"ref":{}}`},
		{name: "search with no params at all", method: plugin.MethodSearch, id: 34, params: ``},
	}
	for _, c := range cases {
		resp, err := v.call(plugin.Request{
			Protocol: plugin.ProtocolVersion,
			ID:       c.id,
			Method:   c.method,
			Params:   json.RawMessage(c.params),
		})
		if err != nil {
			return "", fmt.Errorf("%s: %w", c.name, err)
		}
		if err := wantCode(c.name, resp, plugin.CodeInvalidRequest); err != nil {
			return "", err
		}
	}

	// A line that is not JSON cannot be framed into a request, so the peer can only answer
	// with id 0: the request's id is not trustworthy from a line that did not parse.
	truncated := fmt.Sprintf(`{"protocol":%q,"id":35,"method":"search","params":{`, plugin.ProtocolVersion)
	raw, err := v.exchange(append([]byte(truncated), '\n'))
	if err != nil {
		return "", fmt.Errorf("search with truncated JSON params: %w", err)
	}
	var resp plugin.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("search with truncated JSON params: answered with non-JSON %.120q instead of refusing", raw)
	}
	if err := wantCode("search with truncated JSON params", resp, plugin.CodeInvalidRequest); err != nil {
		return "", err
	}

	return fmt.Sprintf("%d malformed shapes answered %s", len(cases)+1, plugin.CodeInvalidRequest), nil
}

// checkRejectsForeignProtocol requires a specific refusal rather than best-effort guessing.
func (v *pluginVerifier) checkRejectsForeignProtocol() (string, error) {
	resp, err := v.call(plugin.Request{Protocol: "some-other.protocol.v9", ID: 41, Method: plugin.MethodDescribe})
	if err != nil {
		return "", err
	}
	if err := wantCode("foreign protocol version", resp, plugin.CodeInvalidRequest); err != nil {
		return "", err
	}
	return fmt.Sprintf("refused protocol some-other.protocol.v9 with %s", plugin.CodeInvalidRequest), nil
}

// checkRejectsOversizedLine requires the framing cap to be enforced.
//
// Both refusals are acceptable — an error response, or closing the connection, because after
// an over-cap line there is no way to find the next request boundary. What is not acceptable
// is reading the line and answering it, which is exactly what an unbounded reader does.
func (v *pluginVerifier) checkRejectsOversizedLine() (string, error) {
	payload := bytes.Repeat([]byte("x"), plugin.MaxLineBytes+64)
	payload[len(payload)-1] = '\n'

	conn, err := v.dial()
	if err != nil {
		return "", err
	}
	defer conn.Close()

	if _, err := conn.Write(payload); err != nil {
		// The provider stopped reading while the line was still arriving: the frame was refused.
		return "provider closed the connection instead of reading an oversized line", nil
	}
	line, err := readBoundedLine(bufio.NewReader(conn), plugin.MaxLineBytes)
	if err != nil {
		return "provider closed the connection instead of answering an oversized line", nil
	}

	var resp plugin.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return "", fmt.Errorf("answered an oversized line with non-JSON %.120q instead of refusing it", line)
	}
	if resp.Error == nil {
		return "", fmt.Errorf("accepted an oversized line of %d bytes and answered with a result: %.120s",
			len(payload), resp.Result)
	}
	switch resp.Error.Code {
	case plugin.CodeProtocolViolation, plugin.CodeInvalidRequest:
		return fmt.Sprintf("refused with %s", resp.Error.Code), nil
	}
	return "", fmt.Errorf("answered an oversized line with code %q, want %q or %q",
		resp.Error.Code, plugin.CodeProtocolViolation, plugin.CodeInvalidRequest)
}

// readBoundedLine reads one newline-terminated line without buffering more than limit bytes.
//
// pkg/plugin's version is unexported, and verify needs it for the same reason that package
// does: a provider can answer with an unbounded line, and the checker must not be the peer
// that runs out of memory.
func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) > limit {
			return nil, fmt.Errorf("response line exceeds the %d byte cap", limit)
		}
		buf = append(buf, chunk...)
		switch {
		case err == nil:
			return bytes.TrimRight(buf, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			// The reader's buffer filled before a newline; keep accumulating under the cap.
		case errors.Is(err, io.EOF):
			if len(buf) == 0 {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("connection closed after %d bytes without a terminating newline", len(buf))
		default:
			return nil, err
		}
	}
}

// queryDTO and refDTO project the service's types onto the wire types.
//
// The wire DTOs are exported by pkg/plugin but their projections are not, so verify does its
// own: a field renamed on the wire type makes this fail to compile, which is the reminder we
// want, rather than a silent difference between what verify sends and what the client sends.
func queryDTO(q provider.Query) plugin.QueryDTO {
	return plugin.QueryDTO{
		Title:    q.Title,
		Year:     q.Year,
		IMDbID:   q.IMDbID,
		TMDBID:   q.TMDBID,
		Language: q.Language,
	}
}

func refDTO(r provider.Ref) plugin.RefDTO {
	return plugin.RefDTO{
		TMDBID:      r.TMDBID,
		IMDbID:      r.IMDbID,
		SimklID:     r.SimklID,
		TraktID:     r.TraktID,
		WatchmodeID: r.WatchmodeID,
		Title:       r.Title,
		Year:        r.Year,
	}
}

func describeQuery(q provider.Query) string {
	switch {
	case q.TMDBID != 0:
		return fmt.Sprintf("tmdb_id=%d", q.TMDBID)
	case q.IMDbID != "":
		return fmt.Sprintf("imdb_id=%s", q.IMDbID)
	}
	return fmt.Sprintf("title=%q", q.Title)
}

func describeRef(r provider.Ref) string {
	switch {
	case r.TMDBID != 0:
		return fmt.Sprintf("tmdb_id=%d", r.TMDBID)
	case r.IMDbID != "":
		return fmt.Sprintf("imdb_id=%s", r.IMDbID)
	case r.Title != "":
		return fmt.Sprintf("title=%q year=%d", r.Title, r.Year)
	}
	return "an empty ref"
}

// runPluginScaffold writes a runnable provider skeleton.
func runPluginScaffold(args []string) {
	fs := flag.NewFlagSet("plugin scaffold", flag.ExitOnError)
	language := fs.String("language", "go", `language of the skeleton: "go" or "python"`)
	force := fs.Bool("force", false, "write into a directory that already contains files")

	// The documented order puts the directory first and the flags after it, which the stdlib
	// flag package does not accept on its own: it stops parsing at the first positional
	// argument. Splitting them here keeps the documented command working instead of forcing
	// every author to discover that flags must come first.
	flagArgs, positional := splitFlags(fs, args)
	if err := fs.Parse(flagArgs); err != nil {
		os.Exit(1)
	}
	if len(positional) != 1 {
		fmt.Fprintln(os.Stderr, "usage: catalog plugin scaffold <dir> [--language go|python] [--force]")
		os.Exit(1)
	}
	dir := positional[0]

	written, err := scaffoldPlugin(dir, *language, *force)
	if err != nil {
		fmt.Fprintf(os.Stderr, "scaffold failed: %v\n", err)
		os.Exit(1)
	}

	absolute, err := filepath.Abs(dir)
	if err != nil {
		absolute = dir
	}
	fmt.Printf("scaffolded a %s provider in %s\n", strings.ToLower(strings.TrimSpace(*language)), absolute)
	for _, path := range written {
		fmt.Printf("  %s\n", path)
	}

	// The next steps are printed rather than described, because the first thing an author does
	// with a skeleton is run it, and a wrong command here is a support ticket.
	const socket = "/tmp/sample-provider.sock"
	fmt.Println("next:")
	if hasSuffix(written, "main.go") {
		fmt.Printf("  cd %s && go build -o sample . && ./sample -socket %s\n", absolute, socket)
	} else {
		fmt.Printf("  python3 %s --socket %s\n", filepath.Join(absolute, "provider.py"), socket)
	}
	fmt.Printf("  catalog plugin verify --socket %s\n", socket)
}

// hasSuffix reports whether any of paths ends with name, so the printed next step matches the
// language that was actually written.
func hasSuffix(paths []string, name string) bool {
	for _, path := range paths {
		if strings.HasSuffix(path, string(filepath.Separator)+name) || path == name {
			return true
		}
	}
	return false
}

// scaffoldPlugin writes the skeleton for language into dir and returns the paths it wrote.
//
// Refusing a non-empty directory unless forced is deliberate: scaffolding over someone's
// half-written provider would destroy work, and a skeleton that silently overwrote main.go
// would be the worst kind of helpful.
func scaffoldPlugin(dir, language string, force bool) ([]string, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("scaffold needs a target directory")
	}
	files, err := providerSkeletonFiles(language)
	if err != nil {
		return nil, err
	}

	info, err := os.Stat(dir)
	switch {
	case err == nil:
		if !info.IsDir() {
			return nil, fmt.Errorf("%s exists and is not a directory", dir)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", dir, err)
		}
		if len(entries) > 0 && !force {
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				names = append(names, entry.Name())
				if len(names) == 5 {
					break
				}
			}
			return nil, fmt.Errorf("%s already contains %d entr%s (%s); pass --force to write the skeleton alongside them",
				dir, len(entries), plural(len(entries), "y", "ies"), strings.Join(names, ", "))
		}
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create %s: %w", dir, err)
		}
	default:
		return nil, fmt.Errorf("inspect %s: %w", dir, err)
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	written := make([]string, 0, len(names))
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(files[name]), 0o644); err != nil {
			return written, fmt.Errorf("write %s: %w", path, err)
		}
		written = append(written, path)
	}
	return written, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// splitFlags separates a FlagSet's flags from positional arguments, so a command can accept
// them in either order.
//
// It has to ask each flag whether it takes a value: a boolean flag consumes nothing, while
// --language consumes the next argument, and guessing wrongly would silently turn a language
// name into a second directory.
func splitFlags(fs *flag.FlagSet, args []string) (flagArgs, positional []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return flagArgs, append(positional, args[i+1:]...)
		case arg == "-" || !strings.HasPrefix(arg, "-"):
			positional = append(positional, arg)
		default:
			flagArgs = append(flagArgs, arg)
			name, _, hasInlineValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
			spec := fs.Lookup(name)
			if spec == nil || hasInlineValue {
				continue
			}
			if boolFlag, ok := spec.Value.(interface{ IsBoolFlag() bool }); ok && boolFlag.IsBoolFlag() {
				continue
			}
			if i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
		}
	}
	return flagArgs, positional
}

// providerSkeletonFiles returns the files of one skeleton, keyed by file name.
//
// The alias handling is not politeness: "python3" and "py" are what people type, and failing
// on them would be a self-inflicted papercut in the one command meant to welcome authors.
func providerSkeletonFiles(language string) (map[string]string, error) {
	switch strings.ToLower(strings.TrimSpace(language)) {
	case "go", "golang":
		return map[string]string{
			"go.mod":    goProviderModule,
			"main.go":   goProviderMain,
			"README.md": goProviderReadme,
		}, nil
	case "python", "python3", "py":
		return map[string]string{
			"provider.py": pythonProviderSource,
			"README.md":   pythonProviderReadme,
		}, nil
	}
	return nil, fmt.Errorf("unknown --language %q, want \"go\" or \"python\"", language)
}

// goProviderModule is the scaffolded Go module file.
//
// A module file is included so `go build .` and `go run .` work in the generated directory
// without the author first deciding on a module path: the provider depends only on the
// standard library, so the path is a placeholder name, not an import target.
const goProviderModule = `module sampleprovider

go 1.21
`

// goProviderMain is a complete provider: the reference shape an external Go author copies.
//
// It is written without struct tags on purpose — the JSON is decoded into maps — so this
// source can be embedded here as a raw string and so the wire names (tmdb_id, imdb_id) are
// stated exactly once, where they are read.
const goProviderMain = `// Command sampleprovider is a catalogue provider: it answers the llm-catalog provider
// protocol v1 over a Unix socket.
//
// It is a working program, not a template. Build it, run it, and it already answers describe,
// health, search and details for the three films below. Change the catalogue and the manifest,
// and the protocol work is done.
//
// The wire format is newline-delimited JSON: one request line in, exactly one response line
// out, on the same connection, in order. Every response echoes the request id, every error
// carries a code rather than a sentence the caller must interpret, and no line may exceed
// maxLineBytes.
//
// Only the standard library is used. A provider is an independent program: making it depend on
// the catalogue it plugs into would defeat the point of a socket protocol.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const (
	// protocolVersion is the identifier this provider speaks. A request naming any other value
	// is refused instead of guessed at.
	protocolVersion = "llm-catalog.provider.v1"
	// maxLineBytes is the framing limit. A longer line is refused, never buffered: without the
	// cap a peer could make this process allocate without bound.
	maxLineBytes = 1024 * 1024

	providerID      = "sample"
	providerName    = "Sample Provider"
	providerVersion = "1.0.0"
)

// film is one row of this provider's catalogue.
type film struct {
	title    string
	year     int
	tmdbID   int
	imdbID   string
	overview string
	runtime  int
	rating   float64
	genres   []string
}

// catalogue is the data this provider serves. Replace it with your own.
var catalogue = []film{
	{title: "The Matrix", year: 1999, tmdbID: 603, imdbID: "tt0133093", overview: "A hacker learns the world he lives in is a simulation.", runtime: 136, rating: 8.2, genres: []string{"Action", "Science Fiction"}},
	{title: "The Matrix Reloaded", year: 2003, tmdbID: 604, imdbID: "tt0234215", overview: "The resistance fights to protect Zion.", runtime: 138, rating: 7.2, genres: []string{"Action", "Science Fiction"}},
	{title: "Spirited Away", year: 2001, tmdbID: 129, imdbID: "tt0245429", overview: "A girl wanders into a world of spirits.", runtime: 125, rating: 8.5, genres: []string{"Animation", "Fantasy"}},
}

// errLineTooLong reports a request that broke the framing cap.
var errLineTooLong = errors.New("request line exceeds the framing cap")

func main() {
	socketPath := flag.String("socket", "", "path of the Unix socket to create and serve on")
	flag.Parse()

	if *socketPath == "" {
		fmt.Fprintln(os.Stderr, "provider: -socket is required")
		flag.Usage()
		os.Exit(2)
	}
	if err := serve(*socketPath); err != nil {
		fmt.Fprintf(os.Stderr, "provider: %v\n", err)
		os.Exit(1)
	}
}

// serve owns the listener and the process lifetime.
func serve(socketPath string) error {
	// A socket file left behind by a previous run would make Listen fail. The path belongs to
	// this provider, so removing it is safe and is what every socket server does.
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale socket %s: %w", socketPath, err)
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", socketPath, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()

	// Printing a readiness line lets a supervisor tell "listening" from "still starting"
	// without polling the socket or guessing from a timeout.
	fmt.Println("ready")

	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		go handleConn(conn)
	}
}

// handleConn answers requests on one connection until the peer closes it or breaks the frame.
//
// One connection carries requests strictly in order, so a violation always closes it: after a
// truncated or oversized line there is no way to know where the next request begins.
func handleConn(conn net.Conn) {
	defer conn.Close()

	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	for {
		line, err := readLine(reader)
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				// The request id is unknown here, so the response carries 0: a peer that broke the
				// frame cannot expect its own id back, and must not read the zero as success.
				writeResponse(writer, errorResponse(0, "protocol_violation", err.Error()))
			}
			return
		}
		if err := writeResponse(writer, dispatch(line)); err != nil {
			return
		}
	}
}

// readLine reads one newline-terminated line without buffering more than the framing cap.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > maxLineBytes {
			return nil, fmt.Errorf("%w of %d bytes", errLineTooLong, maxLineBytes)
		}
		line = append(line, chunk...)
		switch {
		case err == nil:
			return bytes.TrimRight(line, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			// The buffer filled before a newline; keep accumulating under the cap.
		case errors.Is(err, io.EOF):
			if len(line) == 0 {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("connection closed after %d bytes without a newline", len(line))
		default:
			return nil, err
		}
	}
}

// writeResponse encodes one response object and flushes it.
func writeResponse(w *bufio.Writer, response map[string]any) error {
	payload, err := json.Marshal(response)
	if err != nil {
		// An unencodable response must still answer the peer, or the caller waits out its
		// timeout for a reply that will never come.
		payload, err = json.Marshal(errorResponse(0, "internal", "response could not be encoded: "+err.Error()))
		if err != nil {
			return err
		}
	}
	if _, err := w.Write(append(payload, '\n')); err != nil {
		return err
	}
	return w.Flush()
}

// dispatch answers one request line with one response object.
func dispatch(line []byte) map[string]any {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(line, &envelope); err != nil {
		// The id cannot be trusted from a line that did not parse, so the answer carries 0.
		return errorResponse(0, "invalid_request", "request is not a JSON object: "+err.Error())
	}

	id, _ := uintField(envelope["id"])
	var protocol, method string
	_ = json.Unmarshal(envelope["protocol"], &protocol)
	_ = json.Unmarshal(envelope["method"], &method)

	if protocol != protocolVersion {
		return errorResponse(id, "invalid_request",
			fmt.Sprintf("unsupported protocol %q, expected %q", protocol, protocolVersion))
	}

	switch method {
	case "describe":
		return resultResponse(id, manifest())
	case "health":
		return resultResponse(id, map[string]any{
			"state":  "healthy",
			"reason": "in-memory sample catalogue",
		})
	case "search":
		return searchResponse(id, envelope["params"])
	case "details":
		return detailsResponse(id, envelope["params"])
	case "availability", "artwork":
		// The manifest declares only search and details. Declaring a capability this program
		// cannot serve would make describe pass and every real call fail, so an undeclared
		// method is an unknown method here, not an error about params.
		return errorResponse(id, "unknown_method",
			fmt.Sprintf("%q is not a capability this provider declares", method))
	default:
		return errorResponse(id, "unknown_method", fmt.Sprintf("unknown method %q", method))
	}
}

// manifest is this provider's self-description, and the only promise it makes.
func manifest() map[string]any {
	return map[string]any{
		"id":           providerID,
		"name":         providerName,
		"version":      providerVersion,
		"kind":         "metadata",
		"capabilities": []string{"search", "details"},
		"protocol":     protocolVersion,
	}
}

// searchResponse answers a search, with an empty list for a query it cannot answer.
func searchResponse(id uint64, raw json.RawMessage) map[string]any {
	params, err := paramsObject(raw)
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}
	query, err := paramsObject(params["query"])
	if err != nil {
		return errorResponse(id, "invalid_request", "query: "+err.Error())
	}

	title, err := stringField(query, "title")
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}
	year, err := intField(query, "year")
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}
	tmdbID, err := intField(query, "tmdb_id")
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}
	imdbID, err := stringField(query, "imdb_id")
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}

	if title == "" && tmdbID == 0 && imdbID == "" {
		return errorResponse(id, "invalid_request", "params.query needs a title, tmdb_id or imdb_id")
	}

	candidates := make([]map[string]any, 0, len(catalogue))
	for _, f := range catalogue {
		if !matches(f, title, year, tmdbID, imdbID) {
			continue
		}
		candidates = append(candidates, map[string]any{
			"provider_id":   providerID,
			"provider_name": providerName,
			"title":         f.title,
			"year":          f.year,
			"tmdb_id":       f.tmdbID,
			"imdb_id":       f.imdbID,
			"overview":      f.overview,
			"score":         1.0,
		})
	}
	return resultResponse(id, map[string]any{"candidates": candidates})
}

// matches applies the search rules: an explicit id wins outright, otherwise the title decides
// and a stated year that contradicts the film excludes it. A query that matches nothing is an
// empty list, never an error: "I have never heard of it" is a real answer.
func matches(f film, title string, year, tmdbID int, imdbID string) bool {
	switch {
	case tmdbID != 0:
		return f.tmdbID == tmdbID
	case imdbID != "":
		return f.imdbID == imdbID
	case strings.TrimSpace(title) == "":
		return false
	}
	if year != 0 && year != f.year {
		return false
	}
	return strings.Contains(strings.ToLower(f.title), strings.ToLower(strings.TrimSpace(title)))
}

// detailsResponse answers a lookup, with not_found for a film this provider does not know.
func detailsResponse(id uint64, raw json.RawMessage) map[string]any {
	params, err := paramsObject(raw)
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}
	ref, err := paramsObject(params["ref"])
	if err != nil {
		return errorResponse(id, "invalid_request", "ref: "+err.Error())
	}

	tmdbID, err := intField(ref, "tmdb_id")
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}
	imdbID, err := stringField(ref, "imdb_id")
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}
	title, err := stringField(ref, "title")
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}
	year, err := intField(ref, "year")
	if err != nil {
		return errorResponse(id, "invalid_request", err.Error())
	}

	if tmdbID == 0 && imdbID == "" && strings.TrimSpace(title) == "" {
		return errorResponse(id, "invalid_request", "params.ref needs at least one identifier or a title")
	}

	f, ok := lookup(tmdbID, imdbID, title, year)
	if !ok {
		// not_found is a definitive answer, not a failure: the caller learns this provider does
		// not know the film and moves on instead of retrying.
		return errorResponse(id, "not_found", "this provider has no record matching the given ref")
	}

	return resultResponse(id, map[string]any{"record": map[string]any{
		"title":    f.title,
		"year":     f.year,
		"overview": f.overview,
		"runtime":  f.runtime,
		"genres":   f.genres,
		"tmdb_id":  f.tmdbID,
		"imdb_id":  f.imdbID,
		"rating":   f.rating,
	}})
}

// lookup resolves a ref by id, or by an exact title with an optional year. It never guesses
// between two films with the same title: a wrong resolution is worse than a not_found.
func lookup(tmdbID int, imdbID, title string, year int) (film, bool) {
	switch {
	case tmdbID != 0:
		for _, f := range catalogue {
			if f.tmdbID == tmdbID {
				return f, true
			}
		}
		return film{}, false
	case imdbID != "":
		for _, f := range catalogue {
			if f.imdbID == imdbID {
				return f, true
			}
		}
		return film{}, false
	case strings.TrimSpace(title) != "":
		wanted := strings.ToLower(strings.TrimSpace(title))
		var found []film
		for _, f := range catalogue {
			if strings.ToLower(f.title) != wanted {
				continue
			}
			if year != 0 && year != f.year {
				continue
			}
			found = append(found, f)
		}
		if len(found) == 1 {
			return found[0], true
		}
	}
	return film{}, false
}

// paramsObject decodes a params body as a JSON object, treating an absent body as empty.
//
// Params is optional in the envelope, so a missing body is an empty object and the per-method
// validation reports anything genuinely required.
func paramsObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("params must be a JSON object: %v", err)
	}
	return object, nil
}

// stringField reads one string field, rejecting a wrong type rather than coercing it: a
// silently ignored value is how a provider ends up answering the wrong film.
func stringField(object map[string]json.RawMessage, name string) (string, error) {
	raw, ok := object[name]
	if !ok || len(raw) == 0 {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%s must be a string", name)
	}
	return value, nil
}

// intField reads one integer field, rejecting a wrong type for the same reason.
func intField(object map[string]json.RawMessage, name string) (int, error) {
	raw, ok := object[name]
	if !ok || len(raw) == 0 {
		return 0, nil
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	return value, nil
}

// uintField reads the request id, defaulting to 0 when it is absent or unusable.
func uintField(raw json.RawMessage) (uint64, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	var value uint64
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, fmt.Errorf("id must be a non-negative integer")
	}
	return value, nil
}

func resultResponse(id uint64, result any) map[string]any {
	return map[string]any{"id": id, "result": result}
}

func errorResponse(id uint64, code, message string) map[string]any {
	return map[string]any{"id": id, "error": map[string]any{"code": code, "message": message}}
}
`

// goProviderReadme explains how to run, verify and register the generated skeleton.
//
// Indented code blocks rather than fenced ones: this text is embedded as a raw string, and a
// fenced block would need a character raw strings cannot contain.
const goProviderReadme = `# Sample provider (Go)

Generated by the catalogue command "catalog plugin scaffold --language go".

This is a working provider, not a template with holes. It speaks the catalogue's
out-of-process provider protocol (newline-delimited JSON over a Unix socket) and answers
describe, health, search and details for three sample films, using the Go standard library
only.

## Run it

    go build -o sample .
    ./sample -socket /tmp/sample-provider.sock

The process prints "ready" once the socket is listening.

## Verify it

    catalog plugin verify --socket /tmp/sample-provider.sock

verify runs the conformance rules against the live socket and names every rule that fails, so
a mistake reads "RejectsUnknownMethod: expected error code unknown_method, got a result"
rather than "conformance failed". When the provider's catalogue differs from the samples, pass
its own anchors with --query, --known-tmdb and --missing-tmdb.

## Make it yours

1. Replace the catalogue in main.go with your own films.
2. Change the id, name, version, kind and capability list in the manifest function. Declare
   only what you implement: the catalogue never calls a capability you did not declare, and
   declaring one you cannot serve makes describe pass and every real call fail.
3. Run verify again before registering the provider with a catalogue.

## Register it

Registration is configuration on the catalogue side: point it at this socket path and restart
it. The provider then appears in "catalog providers list" with source external and is called
like any built-in provider. Nothing about this program changes at registration time.
`

// pythonProviderSource is the same provider in Python, standard library only.
//
// It is written to mirror the Go skeleton function for function so an author moving between
// the two reads the protocol, not the language: same dispatch table, same validation, same
// error codes.
const pythonProviderSource = `#!/usr/bin/env python3
"""Sample catalogue provider: llm-catalog provider protocol v1 over a Unix socket.

Generated by the catalogue command "catalog plugin scaffold --language python".

It is a working program, not a template. Run it and it already answers describe, health,
search and details for the three films below:

    python3 provider.py --socket /tmp/sample-provider.sock

The wire format is newline-delimited JSON: one request line in, exactly one response line out,
on the same connection, in order. Every response echoes the request id, every error carries a
code rather than a sentence the caller must interpret, and no line may exceed MAX_LINE_BYTES.

Standard library only, on purpose: a provider is an independent program and should not need a
package index to install.
"""

import argparse
import json
import os
import signal
import socketserver
import sys
import threading

# The identifier this provider speaks. A request naming any other value is refused.
PROTOCOL = "llm-catalog.provider.v1"
# The framing limit. A longer line is refused, never buffered: without the cap a peer could
# make this process allocate without bound.
MAX_LINE_BYTES = 1024 * 1024

PROVIDER_ID = "sample"
PROVIDER_NAME = "Sample Provider"
PROVIDER_VERSION = "1.0.0"

# The data this provider serves. Replace it with your own.
CATALOGUE = [
    {
        "title": "The Matrix",
        "year": 1999,
        "tmdb_id": 603,
        "imdb_id": "tt0133093",
        "overview": "A hacker learns the world he lives in is a simulation.",
        "runtime": 136,
        "rating": 8.2,
        "genres": ["Action", "Science Fiction"],
    },
    {
        "title": "The Matrix Reloaded",
        "year": 2003,
        "tmdb_id": 604,
        "imdb_id": "tt0234215",
        "overview": "The resistance fights to protect Zion.",
        "runtime": 138,
        "rating": 7.2,
        "genres": ["Action", "Science Fiction"],
    },
    {
        "title": "Spirited Away",
        "year": 2001,
        "tmdb_id": 129,
        "imdb_id": "tt0245429",
        "overview": "A girl wanders into a world of spirits.",
        "runtime": 125,
        "rating": 8.5,
        "genres": ["Animation", "Fantasy"],
    },
]


def manifest():
    """Return this provider's self-description, and the only promise it makes."""
    return {
        "id": PROVIDER_ID,
        "name": PROVIDER_NAME,
        "version": PROVIDER_VERSION,
        "kind": "metadata",
        "capabilities": ["search", "details"],
        "protocol": PROTOCOL,
    }


def result_response(request_id, result):
    return {"id": request_id, "result": result}


def error_response(request_id, code, message):
    return {"id": request_id, "error": {"code": code, "message": message}}


def params_object(raw, name="params"):
    """Decode a params body as a JSON object, treating an absent body as empty."""
    if raw is None:
        return {}
    if not isinstance(raw, dict):
        raise ValueError("%s must be a JSON object" % name)
    return raw


def string_field(obj, name):
    """Read one string field, rejecting a wrong type rather than coercing it."""
    value = obj.get(name)
    if value is None:
        return ""
    if not isinstance(value, str):
        raise ValueError("%s must be a string" % name)
    return value


def int_field(obj, name):
    """Read one integer field, rejecting a wrong type for the same reason."""
    value = obj.get(name)
    if value is None:
        return 0
    if isinstance(value, bool) or not isinstance(value, int):
        raise ValueError("%s must be an integer" % name)
    return value


def matches(film, title, year, tmdb_id, imdb_id):
    """Apply the search rules.

    An explicit id wins outright, otherwise the title decides and a stated year that
    contradicts the film excludes it. A query that matches nothing produces an empty list,
    never an error: "I have never heard of it" is a real answer.
    """
    if tmdb_id != 0:
        return film["tmdb_id"] == tmdb_id
    if imdb_id != "":
        return film["imdb_id"] == imdb_id
    if title.strip() == "":
        return False
    if year != 0 and year != film["year"]:
        return False
    return title.strip().lower() in film["title"].lower()


def lookup(tmdb_id, imdb_id, title, year):
    """Resolve a ref by id, or by an exact title with an optional year.

    It never guesses between two films with the same title: a wrong resolution is worse than
    a not_found.
    """
    if tmdb_id != 0:
        for film in CATALOGUE:
            if film["tmdb_id"] == tmdb_id:
                return film
        return None
    if imdb_id != "":
        for film in CATALOGUE:
            if film["imdb_id"] == imdb_id:
                return film
        return None
    if title.strip() != "":
        wanted = title.strip().lower()
        found = [
            film
            for film in CATALOGUE
            if film["title"].lower() == wanted and (year == 0 or film["year"] == year)
        ]
        if len(found) == 1:
            return found[0]
    return None


def search_response(request_id, raw):
    try:
        params = params_object(raw)
        query = params_object(params.get("query"), "query")
        title = string_field(query, "title")
        year = int_field(query, "year")
        tmdb_id = int_field(query, "tmdb_id")
        imdb_id = string_field(query, "imdb_id")
    except ValueError as exc:
        return error_response(request_id, "invalid_request", str(exc))

    if title == "" and tmdb_id == 0 and imdb_id == "":
        return error_response(
            request_id, "invalid_request", "params.query needs a title, tmdb_id or imdb_id"
        )

    candidates = []
    for film in CATALOGUE:
        if not matches(film, title, year, tmdb_id, imdb_id):
            continue
        candidates.append(
            {
                "provider_id": PROVIDER_ID,
                "provider_name": PROVIDER_NAME,
                "title": film["title"],
                "year": film["year"],
                "tmdb_id": film["tmdb_id"],
                "imdb_id": film["imdb_id"],
                "overview": film["overview"],
                "score": 1.0,
            }
        )
    return result_response(request_id, {"candidates": candidates})


def details_response(request_id, raw):
    try:
        params = params_object(raw)
        ref = params_object(params.get("ref"), "ref")
        tmdb_id = int_field(ref, "tmdb_id")
        imdb_id = string_field(ref, "imdb_id")
        title = string_field(ref, "title")
        year = int_field(ref, "year")
    except ValueError as exc:
        return error_response(request_id, "invalid_request", str(exc))

    if tmdb_id == 0 and imdb_id == "" and title.strip() == "":
        return error_response(
            request_id, "invalid_request", "params.ref needs at least one identifier or a title"
        )

    film = lookup(tmdb_id, imdb_id, title, year)
    if film is None:
        # not_found is a definitive answer, not a failure: the caller learns this provider does
        # not know the film and moves on instead of retrying.
        return error_response(
            request_id, "not_found", "this provider has no record matching the given ref"
        )

    return result_response(
        request_id,
        {
            "record": {
                "title": film["title"],
                "year": film["year"],
                "overview": film["overview"],
                "runtime": film["runtime"],
                "genres": film["genres"],
                "tmdb_id": film["tmdb_id"],
                "imdb_id": film["imdb_id"],
                "rating": film["rating"],
            }
        },
    )


def dispatch(line):
    """Answer one request line with one response object."""
    try:
        envelope = json.loads(line)
    except ValueError as exc:
        # The id cannot be trusted from a line that did not parse, so the answer carries 0.
        return error_response(0, "invalid_request", "request is not JSON: %s" % exc)

    if not isinstance(envelope, dict):
        return error_response(0, "invalid_request", "request must be a JSON object")

    request_id = envelope.get("id", 0)
    if isinstance(request_id, bool) or not isinstance(request_id, int):
        return error_response(0, "invalid_request", "id must be a non-negative integer")

    protocol = envelope.get("protocol", "")
    method = envelope.get("method", "")

    if protocol != PROTOCOL:
        return error_response(
            request_id,
            "invalid_request",
            "unsupported protocol %r, expected %r" % (protocol, PROTOCOL),
        )

    if method == "describe":
        return result_response(request_id, manifest())
    if method == "health":
        return result_response(
            request_id, {"state": "healthy", "reason": "in-memory sample catalogue"}
        )
    if method == "search":
        return search_response(request_id, envelope.get("params"))
    if method == "details":
        return details_response(request_id, envelope.get("params"))
    if method in ("availability", "artwork"):
        # The manifest declares only search and details. Declaring a capability this program
        # cannot serve would make describe pass and every real call fail, so an undeclared
        # method is an unknown method here, not an error about params.
        return error_response(
            request_id,
            "unknown_method",
            "%r is not a capability this provider declares" % method,
        )
    return error_response(request_id, "unknown_method", "unknown method %r" % method)


class Handler(socketserver.StreamRequestHandler):
    """Answer requests on one connection, one response line per request line."""

    def handle(self):
        while True:
            # Bounded read: one byte over the cap is enough to know the line is illegal, so the
            # process never buffers a line it has already decided to refuse.
            line = self.rfile.readline(MAX_LINE_BYTES + 1)
            if not line:
                return
            if len(line) > MAX_LINE_BYTES or not line.endswith(b"\n"):
                # The framing is gone: refuse, then close, because the next byte on the wire is
                # not the start of a request.
                self.reply(
                    error_response(
                        0,
                        "protocol_violation",
                        "request line exceeds the %d byte cap" % MAX_LINE_BYTES,
                    )
                )
                return
            self.reply(dispatch(line.decode("utf-8", "replace")))

    def reply(self, body):
        self.wfile.write(json.dumps(body).encode("utf-8") + b"\n")
        self.wfile.flush()


class Server(socketserver.ThreadingUnixStreamServer):
    """One thread per connection, so a slow client cannot block the accept loop."""

    daemon_threads = True


def main(argv=None):
    parser = argparse.ArgumentParser(description="Sample llm-catalog provider.")
    parser.add_argument(
        "--socket", required=True, help="path of the Unix socket to create and serve on"
    )
    args = parser.parse_args(argv)

    # A socket file left behind by a previous run would make the bind fail. The path belongs to
    # this provider, so removing it is safe and is what every socket server does.
    try:
        os.unlink(args.socket)
    except FileNotFoundError:
        pass

    server = Server(args.socket, Handler)

    def stop(_signum=None, _frame=None):
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGINT, stop)
    signal.signal(signal.SIGTERM, stop)

    # Printing a readiness line lets a supervisor tell "listening" from "still starting"
    # without polling the socket or guessing from a timeout.
    print("ready", flush=True)
    try:
        server.serve_forever()
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
`

// pythonProviderReadme is the Python counterpart of goProviderReadme.
const pythonProviderReadme = `# Sample provider (Python)

Generated by the catalogue command "catalog plugin scaffold --language python".

This is a working provider, not a template with holes. It speaks the catalogue's
out-of-process provider protocol (newline-delimited JSON over a Unix socket) and answers
describe, health, search and details for three sample films, using the Python standard
library only.

## Run it

    python3 provider.py --socket /tmp/sample-provider.sock

The process prints "ready" once the socket is listening.

## Verify it

    catalog plugin verify --socket /tmp/sample-provider.sock

verify runs the conformance rules against the live socket and names every rule that fails, so
a mistake reads "RejectsUnknownMethod: expected error code unknown_method, got a result"
rather than "conformance failed". When the provider's catalogue differs from the samples, pass
its own anchors with --query, --known-tmdb and --missing-tmdb.

## Make it yours

1. Replace CATALOGUE with your own films.
2. Change the id, name, version, kind and capability list in manifest(). Declare only what you
   implement: the catalogue never calls a capability you did not declare, and declaring one
   you cannot serve makes describe pass and every real call fail.
3. Run verify again before registering the provider with a catalogue.

## Register it

Registration is configuration on the catalogue side: point it at this socket path and restart
it. The provider then appears in "catalog providers list" with source external and is called
like any built-in provider. Nothing about this program changes at registration time.
`
