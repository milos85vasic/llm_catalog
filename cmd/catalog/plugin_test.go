package main

// Tests for the plugin authoring commands.
//
// Every provider under test here is a real process behind a real Unix socket: the point of
// this command is that a third party's program, written without our packages, behaves as the
// protocol says. A test that stubbed the socket would prove the mock agrees with itself and
// nothing about what ships. The generated skeletons are therefore built (or started with
// python3) and verified exactly as an author would, and the same sockets are handed to
// pkg/plugin's conformance suite as an independent oracle, so this runner cannot drift away
// from the contract it claims to enforce.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"go/format"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"llm-catalog/pkg/plugin"
	"llm-catalog/pkg/provider"
)

// pluginHelperEnv marks a child process that should run the plugin command instead of the
// tests. The command exits through os.Exit, which no in-process call can observe, so its exit
// status is only testable from a real process.
const pluginHelperEnv = "CATALOG_PLUGIN_TEST_COMMAND"

// shortTempDir returns a fresh directory whose path is short enough to bind a Unix socket.
//
// The default temporary directory on this host is deep enough that a nested test path can
// approach the 108-byte sun_path limit, which fails as an unrelated-looking bind error.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "llmplug")
	if err != nil {
		t.Fatalf("create temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// lockedBuffer collects a subprocess's stderr, which is written from another goroutine while
// a failing assertion reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startProvider runs a provider process and waits until its socket accepts connections.
//
// Readiness is taken from the provider's own "ready" line rather than from a sleep: a slow
// machine and a provider that crashed on startup look identical to a fixed delay, and the
// crash is the case worth reporting with its stderr attached.
func startProvider(t *testing.T, socketPath, name string, args ...string) {
	t.Helper()

	cmd := exec.Command(name, args...)
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("capture %s stdout: %v", name, err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})

	ready := make(chan string, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil && line == "" {
			ready <- ""
			return
		}
		ready <- strings.TrimSpace(line)
	}()

	select {
	case line := <-ready:
		if line != "ready" {
			t.Fatalf("provider printed %q instead of ready; stderr:\n%s", line, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("provider did not report readiness within 30s; stderr:\n%s", stderr.String())
	}

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.Dial("unix", socketPath)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("socket %s never accepted a connection; stderr:\n%s", socketPath, stderr.String())
}

// renderReport formats a report for a failure message.
func renderReport(report pluginReport) string {
	var buf bytes.Buffer
	printPluginReport(&buf, report)
	return buf.String()
}

// assertNoPlaceholders enforces "the generated skeleton is a program, not a template".
//
// This is the one property a reviewer cannot check by running the code: a TODO inside a
// method that happens never to be exercised would pass every other test here.
func assertNoPlaceholders(t *testing.T, name, source string) {
	t.Helper()
	for _, marker := range []string{"TODO", "FIXME", "XXX", "unimplemented", "not implemented"} {
		if strings.Contains(source, marker) {
			t.Fatalf("%s contains the placeholder marker %q; a scaffolded skeleton must be complete", name, marker)
		}
	}
}

// assertStandalone enforces that the skeleton does not depend on this repository.
//
// It is the whole premise of a socket protocol: an author in another language, in another
// module, on another machine, must not need anything from here but the protocol.
func assertStandalone(t *testing.T, name, source string) {
	t.Helper()
	for _, marker := range []string{"llm-catalog/pkg", "llm-catalog/internal", "llm-catalog/cmd"} {
		if strings.Contains(source, marker) {
			t.Fatalf("%s references %q; a scaffolded provider must not import this repository", name, marker)
		}
	}
}

// TestScaffoldGoProviderPassesVerify is T021/T022: the generated Go skeleton builds, runs and
// clears the same standard the reference implementation clears.
func TestScaffoldGoProviderPassesVerify(t *testing.T) {
	root := shortTempDir(t)
	dir := filepath.Join(root, "provider")

	written, err := scaffoldPlugin(dir, "go", false)
	if err != nil {
		t.Fatalf("scaffold a Go provider: %v", err)
	}
	assertWritten(t, written, "go.mod", "main.go", "README.md")

	source := readFile(t, filepath.Join(dir, "main.go"))
	assertNoPlaceholders(t, "main.go", source)
	assertStandalone(t, "main.go", source)

	// The skeleton is source we ship: it must parse, and it must already be what gofmt writes,
	// because a generated file that is not formatted invites the author to reformat it and
	// diff noise with it.
	formatted, err := format.Source([]byte(source))
	if err != nil {
		t.Fatalf("the scaffolded main.go does not parse: %v", err)
	}
	if string(formatted) != source {
		t.Fatalf("the scaffolded main.go is not gofmt-clean")
	}

	// Building in the generated directory proves the module is self-contained: it is outside
	// this repository and has no dependency on it.
	binary := filepath.Join(root, "provider-bin")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("the scaffolded Go provider does not build: %v\n%s", err, out)
	}

	socketPath := filepath.Join(root, "go.sock")
	startProvider(t, socketPath, binary, "-socket", socketPath)

	report := verifyProvider(socketPath, 15*time.Second, sampleFixtures())
	if !report.OK() {
		t.Fatalf("verify failed against the generated Go provider:\n%s", renderReport(report))
	}

	// The command itself, not only its logic: the exit status and the printed lines are what a
	// script or an author actually depends on, and they are decided in the os.Exit paths that
	// no in-process call can observe.
	out, exit := runPluginCLI(t, "verify", "--socket", socketPath)
	if exit != 0 {
		t.Fatalf("catalog plugin verify exited %d for a conforming provider:\n%s", exit, out)
	}
	if !strings.Contains(out, "PASS ManifestIsValid") || !strings.Contains(out, "checks, all passed") {
		t.Fatalf("the command did not report its per-check results:\n%s", out)
	}

	// Independent oracle: pkg/plugin's own suite must agree, so a check this runner forgets
	// (or a rule the suite tightens later) shows up here rather than in a third party's bug
	// report.
	plugin.Suite{SocketPath: socketPath, Fixtures: sampleFixtures(), Timeout: 15 * time.Second}.Run(t)
}

// TestScaffoldPythonProviderPassesVerify is T021/T023: the same standard, in another language,
// with nothing installed.
func TestScaffoldPythonProviderPassesVerify(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed, so the Python skeleton cannot be exercised")
	}

	root := shortTempDir(t)
	dir := filepath.Join(root, "provider")

	written, err := scaffoldPlugin(dir, "python", false)
	if err != nil {
		t.Fatalf("scaffold a Python provider: %v", err)
	}
	assertWritten(t, written, "README.md", "provider.py")

	source := readFile(t, filepath.Join(dir, "provider.py"))
	assertNoPlaceholders(t, "provider.py", source)
	assertStandalone(t, "provider.py", source)

	socketPath := filepath.Join(root, "python.sock")
	startProvider(t, socketPath, python, filepath.Join(dir, "provider.py"), "--socket", socketPath)

	report := verifyProvider(socketPath, 15*time.Second, sampleFixtures())
	if !report.OK() {
		t.Fatalf("verify failed against the generated Python provider:\n%s", renderReport(report))
	}

	plugin.Suite{SocketPath: socketPath, Fixtures: sampleFixtures(), Timeout: 15 * time.Second}.Run(t)
}

// TestVerifyNamesBadIDecho is T025 for the envelope: a provider that answers one id off is the
// classic desynchronised-stream symptom, and the report has to say so.
func TestVerifyNamesBadIDecho(t *testing.T) {
	socketPath := startFakeProvider(t, func(req plugin.Request) plugin.Response {
		// Structurally valid answer, wrong id: everything downstream would be attributed to the
		// wrong request.
		return plugin.Response{ID: req.ID + 1, Result: json.RawMessage(`{}`)}
	})

	report := verifyProvider(socketPath, 5*time.Second, sampleFixtures())
	if report.OK() {
		t.Fatalf("verify passed a provider that does not echo request ids:\n%s", renderReport(report))
	}

	check, ok := report.Check("EchoesRequestID")
	if !ok {
		t.Fatalf("EchoesRequestID was not reported at all:\n%s", renderReport(report))
	}
	if check.Passed {
		t.Fatalf("EchoesRequestID passed against a provider that answers one id late")
	}
	if !strings.Contains(check.Detail, "does not echo request id") {
		t.Fatalf("the failure does not name the violation: %q", check.Detail)
	}

	if out := renderReport(report); !strings.Contains(out, "FAIL EchoesRequestID") || !strings.Contains(out, "does not echo") {
		t.Fatalf("the printed report does not carry the named violation:\n%s", out)
	}
}

// TestVerifyNamesAcceptedViolations is T025 for the provider-side rules.
//
// The fake provider answers the happy path correctly and enforces nothing else, so the report
// must be a diagnosis — the closed rules pass, the open ones fail and each names what it saw.
// A blanket "everything failed" would be useless to the author it is written for.
func TestVerifyNamesAcceptedViolations(t *testing.T) {
	socketPath := startFakeProvider(t, laxAnswer)

	report := verifyProvider(socketPath, 5*time.Second, sampleFixtures())
	if report.OK() {
		t.Fatalf("verify passed a provider that enforces none of the protocol's rules:\n%s", renderReport(report))
	}

	for _, expect := range []struct {
		check  string
		detail string
	}{
		{check: "RejectsUnknownMethod", detail: `expected error code "unknown_method"`},
		{check: "RejectsMalformedParams", detail: `expected error code "invalid_request"`},
		{check: "RejectsForeignProtocol", detail: `expected error code "invalid_request"`},
		{check: "RejectsOversizedLine", detail: "oversized line"},
	} {
		check, ok := report.Check(expect.check)
		if !ok {
			t.Fatalf("%s was not reported at all:\n%s", expect.check, renderReport(report))
		}
		if check.Passed {
			t.Fatalf("%s passed against a provider that never validates input", expect.check)
		}
		if !strings.Contains(check.Detail, expect.detail) {
			t.Fatalf("%s failed with %q, which does not name the violation (%q)", expect.check, check.Detail, expect.detail)
		}
	}

	// The rules the fake honours must still pass, or the report blames the provider for
	// everything and tells the author nothing.
	for _, name := range []string{
		"ManifestIsValid", "EchoesRequestID", "HealthIsActionable",
		"SearchFindsCandidates", "DetailsResolvesKnownRef", "NotFoundIsHealthy",
	} {
		check, ok := report.Check(name)
		if !ok {
			t.Fatalf("%s was not reported at all:\n%s", name, renderReport(report))
		}
		if !check.Passed {
			t.Fatalf("%s failed against a provider that answers it correctly: %s", name, check.Detail)
		}
	}

	out := renderReport(report)
	if !strings.Contains(out, "PASS ManifestIsValid") || !strings.Contains(out, "FAIL RejectsUnknownMethod") {
		t.Fatalf("the printed report does not separate passing rules from failing ones:\n%s", out)
	}

	// The exit status is the contract with CI: a broken provider must make the command fail.
	cliOut, exit := runPluginCLI(t, "verify", "--socket", socketPath)
	if exit == 0 {
		t.Fatalf("catalog plugin verify exited 0 for a provider that breaks the protocol:\n%s", cliOut)
	}
	if !strings.Contains(cliOut, "FAIL RejectsUnknownMethod") {
		t.Fatalf("the command did not name the failing rule:\n%s", cliOut)
	}
}

// TestScaffoldCommand exercises the scaffold entry point end to end, including the next-step
// hint: a scaffold whose printed follow-up is wrong is worse than no scaffold.
func TestScaffoldCommand(t *testing.T) {
	dir := filepath.Join(shortTempDir(t), "provider")

	out, exit := runPluginCLI(t, "scaffold", dir, "--language", "python")
	if exit != 0 {
		t.Fatalf("catalog plugin scaffold exited %d:\n%s", exit, out)
	}
	for _, path := range []string{"provider.py", "README.md"} {
		if _, err := os.Stat(filepath.Join(dir, path)); err != nil {
			t.Fatalf("the command reported success but did not write %s: %v", path, err)
		}
	}
	if !strings.Contains(out, "catalog plugin verify --socket") {
		t.Fatalf("the command did not print the follow-up an author needs:\n%s", out)
	}

	// No subcommand, and a mistyped one, must both fail with usage rather than doing work.
	out, exit = runPluginCLI(t)
	if exit == 0 || !strings.Contains(out, "Usage: catalog plugin") {
		t.Fatalf("catalog plugin with no subcommand exited %d:\n%s", exit, out)
	}
	out, exit = runPluginCLI(t, "nonsense")
	if exit == 0 || !strings.Contains(out, `unknown plugin subcommand "nonsense"`) {
		t.Fatalf("catalog plugin nonsense exited %d:\n%s", exit, out)
	}
}

// TestVerifyFailsOnAbsentSocket proves the command fails closed when there is nothing to talk
// to, instead of reporting an empty success.
func TestVerifyFailsOnAbsentSocket(t *testing.T) {
	socketPath := filepath.Join(shortTempDir(t), "absent.sock")

	report := verifyProvider(socketPath, 2*time.Second, sampleFixtures())
	if report.OK() {
		t.Fatalf("verify passed a socket that does not exist:\n%s", renderReport(report))
	}
	if report.Identity != "" {
		t.Fatalf("verify reported identity %q for a provider it never reached", report.Identity)
	}

	check, ok := report.Check("ManifestIsValid")
	if !ok {
		t.Fatalf("ManifestIsValid was not reported at all:\n%s", renderReport(report))
	}
	if !strings.Contains(check.Detail, "dial") {
		t.Fatalf("the failure does not say the socket could not be dialled: %q", check.Detail)
	}
}

// TestScaffoldRefusesNonEmptyDirectory is T024, including the part that matters most: a
// refused scaffold must not have written anything.
func TestScaffoldRefusesNonEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(existing, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("seed the directory: %v", err)
	}

	_, err := scaffoldPlugin(dir, "go", false)
	if err == nil {
		t.Fatal("scaffolding into a non-empty directory must be refused")
	}
	if !strings.Contains(err.Error(), "--force") {
		t.Fatalf("the refusal must name the escape hatch, got %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the directory after a refused scaffold: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("a refused scaffold wrote %d extra entries", len(entries)-1)
	}
	if got := readFile(t, existing); got != "keep me" {
		t.Fatalf("a refused scaffold modified the existing file: %q", got)
	}

	// --force writes beside the existing files and still never destroys them.
	written, err := scaffoldPlugin(dir, "go", true)
	if err != nil {
		t.Fatalf("scaffold with --force: %v", err)
	}
	assertWritten(t, written, "go.mod", "main.go", "README.md")
	if got := readFile(t, existing); got != "keep me" {
		t.Fatalf("scaffolding with --force modified the existing file: %q", got)
	}
}

// TestScaffoldRejectsUnknownLanguage proves a typo cannot produce half a skeleton.
func TestScaffoldRejectsUnknownLanguage(t *testing.T) {
	dir := t.TempDir()

	if _, err := scaffoldPlugin(dir, "rust", false); err == nil {
		t.Fatal("an unknown --language must be refused")
	} else if !strings.Contains(err.Error(), "go") || !strings.Contains(err.Error(), "python") {
		t.Fatalf("the refusal must name the supported languages, got %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the directory: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("a refused scaffold wrote %d entries", len(entries))
	}
}

// TestVerifyRejectsIncompleteFixtures guards the CLI check that keeps an under-specified run
// from being reported as a provider defect.
func TestVerifyRejectsIncompleteFixtures(t *testing.T) {
	if problem := fixturesProblem(sampleFixtures()); problem != "" {
		t.Fatalf("the sample fixtures must be complete: %s", problem)
	}

	incomplete := sampleFixtures()
	incomplete.MissingRef = provider.Ref{}
	if problem := fixturesProblem(incomplete); problem == "" {
		t.Fatal("a missing MissingRef fixture must be refused")
	}
}

// assertWritten checks that exactly the expected files were generated, in a stable order.
func assertWritten(t *testing.T, written []string, want ...string) {
	t.Helper()

	got := make([]string, 0, len(written))
	for _, path := range written {
		got = append(got, filepath.Base(path))
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("scaffold reported %s but it is not on disk: %v", path, err)
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scaffold wrote %v, want %v", got, want)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// startFakeProvider serves a provider whose answers come from answer.
//
// It exists so a test can state one specific misbehaviour and prove verify names it. The
// reading here is deliberately naive (an unbounded line read) because that is exactly the bug
// a lax provider has; the checker under test is the side that must stay bounded.
func startFakeProvider(t *testing.T, answer func(req plugin.Request) plugin.Response) string {
	t.Helper()

	socketPath := filepath.Join(shortTempDir(t), "fake.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen on %s: %v", socketPath, err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil && len(line) == 0 {
					return
				}
				var req plugin.Request
				// A provider that never validates its input still has to answer something; the
				// zero request is what its dispatch table will see.
				_ = json.Unmarshal(line, &req)

				body, err := json.Marshal(answer(req))
				if err != nil {
					return
				}
				_, _ = conn.Write(append(body, '\n'))
			}()
		}
	}()

	return socketPath
}

// laxAnswer is a provider that is right about the happy path and refuses nothing.
//
// Every branch here is a rule from the protocol that this provider does not enforce: it
// ignores a foreign protocol string, answers an unknown method with a result, accepts
// malformed params, and never notices an oversized line. It is the shape of a hand-rolled
// server that only ever tested the successful call.
func laxAnswer(req plugin.Request) plugin.Response {
	manifest := plugin.Manifest{
		ID:           "lax",
		Name:         "Lax Provider",
		Version:      "1.0.0",
		Kind:         string(provider.KindMetadata),
		Capabilities: []string{string(provider.CapSearch), string(provider.CapDetails)},
		Protocol:     plugin.ProtocolVersion,
	}

	switch req.Method {
	case plugin.MethodDescribe:
		return encodeResult(req.ID, manifest)

	case plugin.MethodHealth:
		return encodeResult(req.ID, plugin.HealthResult{State: string(provider.HealthHealthy), Reason: "lax"})

	case plugin.MethodSearch:
		var params plugin.SearchParams
		// The decode error is ignored on purpose: a query whose title is the number 42 becomes
		// an empty query here instead of an invalid_request.
		_ = json.Unmarshal(req.Params, &params)
		if !strings.Contains(strings.ToLower(params.Query.Title), "matrix") {
			return encodeResult(req.ID, plugin.SearchResult{Candidates: []plugin.CandidateDTO{}})
		}
		return encodeResult(req.ID, plugin.SearchResult{Candidates: []plugin.CandidateDTO{{
			ProviderID:   "lax",
			ProviderName: "Lax Provider",
			Title:        "The Matrix",
			Year:         1999,
			TMDBID:       603,
		}}})

	case plugin.MethodDetails:
		var params plugin.RefParams
		_ = json.Unmarshal(req.Params, &params)
		if params.Ref.TMDBID == sampleKnownTMDB {
			return encodeResult(req.ID, plugin.DetailsResult{Record: plugin.RecordDTO{
				Title:  "The Matrix",
				Year:   1999,
				TMDBID: sampleKnownTMDB,
			}})
		}
		if params.Ref.TMDBID == sampleMissingTMDB {
			return plugin.Response{ID: req.ID, Error: &plugin.ErrorBody{
				Code:    plugin.CodeNotFound,
				Message: "lax provider has no record for that ref",
			}}
		}
		// Anything else — including an empty ref — gets a result rather than a refusal.
		return encodeResult(req.ID, plugin.DetailsResult{Record: plugin.RecordDTO{Title: "unvalidated"}})
	}

	// Unknown method, foreign protocol, unparseable line: all answered with a result.
	return encodeResult(req.ID, plugin.SearchResult{Candidates: []plugin.CandidateDTO{}})
}

// encodeResult marshals a result body into a response.
func encodeResult(id uint64, result any) plugin.Response {
	raw, err := json.Marshal(result)
	if err != nil {
		return plugin.Response{ID: id, Error: &plugin.ErrorBody{Code: plugin.CodeInternal, Message: err.Error()}}
	}
	return plugin.Response{ID: id, Result: raw}
}

// TestPluginCommandHelper is not a test: it is the child half of runPluginCLI.
//
// It is named as a test so the parent can select it with -test.run, and it skips in every
// ordinary run so it costs nothing.
func TestPluginCommandHelper(t *testing.T) {
	if os.Getenv(pluginHelperEnv) != "1" {
		t.Skip("only runs as the child of runPluginCLI")
	}

	separator := -1
	for i, arg := range os.Args {
		if arg == "--" {
			separator = i
			break
		}
	}
	if separator < 0 {
		t.Fatalf("the helper process needs -- before the command arguments, got %q", os.Args)
	}

	// runPlugin returns only when the command succeeded; its os.Exit paths are the ones the
	// parent is asserting on. Exiting 0 here keeps the test framework's own reporting out of
	// the output the parent inspects.
	runPlugin(os.Args[separator+1:])
	os.Exit(0)
}

// runPluginCLI runs `catalog plugin <args>` in a child process and returns its combined output
// and exit status.
func runPluginCLI(t *testing.T, args ...string) (string, int) {
	t.Helper()

	childArgs := append([]string{"-test.run=^TestPluginCommandHelper$", "--"}, args...)
	cmd := exec.Command(os.Args[0], childArgs...)
	cmd.Env = append(os.Environ(), pluginHelperEnv+"=1")

	output, err := cmd.CombinedOutput()
	if err == nil {
		return string(output), 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("running the plugin command: %v\n%s", err, output)
	}
	return string(output), exitErr.ExitCode()
}
