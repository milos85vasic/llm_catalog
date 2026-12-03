// Package pythonprovider holds the conformance run for the non-Go reference provider.
//
// Every other provider example in this repository is Go, which demonstrates that the
// protocol works but not the thing the protocol was chosen for: that a provider can be
// written in another language. This test makes that a demonstrated fact by starting
// provider.py as a real operating-system process, on a real Unix socket, and holding it to
// the same plugin.Suite the Go reference host must pass.
//
// Nothing here is a mock or a skip: if python3 is absent, or the provider fails to answer,
// the test fails with the provider's own output attached. A skipped conformance run would
// let an unusable provider look acceptable, which is the one outcome worth designing against.
package pythonprovider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"llm-catalog/pkg/plugin"
	"llm-catalog/pkg/provider"
)

const (
	// providerSource is the provider, resolved relative to this package directory, which is
	// the test's working directory.
	providerSource = "provider.py"

	// readinessBudget bounds how long the provider gets to answer a health request. It is
	// generous because a cold interpreter on a loaded machine is slow, and a fixed sleep
	// would be either too short there or wasted time everywhere else.
	readinessBudget = 20 * time.Second

	// probeTimeout bounds one readiness attempt, so a socket that accepts connections but
	// never answers cannot consume the whole readiness budget in a single probe.
	probeTimeout = 2 * time.Second

	// callTimeout bounds every call the conformance suite makes to the provider.
	callTimeout = 10 * time.Second
)

// TestPythonProviderConforms is the test CI runs: a foreign-language process, the shared
// conformance suite, every check.
func TestPythonProviderConforms(t *testing.T) {
	python := pythonInterpreter(t)
	script := providerPath(t)

	// t.TempDir() is created before the process so its cleanup runs after the process is
	// stopped: the socket file must outlive the provider that owns it.
	socketPath := filepath.Join(t.TempDir(), "provider.sock")

	proc := startProvider(t, python, script, socketPath)
	waitForHealth(t, socketPath, proc)

	// One check before the suite, so a failure to talk to the Python provider is reported as
	// that rather than as a conformance violation. It also proves the records really are the
	// provider's own synthetic fixtures: if this file were pointed at some other socket, the
	// suite could pass against a provider nobody wrote in Python.
	t.Run("ServesThePythonCataloguesSyntheticRecords", func(t *testing.T) {
		client := newClient(t, socketPath)
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()

		identity := client.Identity()
		if identity.ID != "python-reference" {
			t.Fatalf("the provider answers as %q, want %q", identity.ID, "python-reference")
		}

		candidates, err := client.Search(ctx, provider.Query{Title: "Synthetic Feature Alpha"})
		if err != nil {
			t.Fatalf("search for the synthetic fixture failed: %v", err)
		}
		if len(candidates) != 1 {
			t.Fatalf("search for the synthetic fixture returned %d candidates, want 1: %+v", len(candidates), candidates)
		}
		if got := candidates[0].ProviderID; got != identity.ID {
			t.Fatalf("candidate attributes itself to %q but the manifest id is %q", got, identity.ID)
		}
		// The records are fixtures, and must stay obviously so: a real film title here would
		// mean the example had become a data source nobody checked.
		if !strings.HasPrefix(candidates[0].Title, "Synthetic ") {
			t.Fatalf("candidate title %q is not an obviously synthetic record", candidates[0].Title)
		}
	})

	plugin.Suite{
		SocketPath: socketPath,
		Fixtures:   pythonFixtures(),
		Timeout:    callTimeout,
	}.Run(t)
}

// pythonFixtures are the anchors the conformance suite needs, matching CATALOGUE in
// provider.py. They cannot be derived: only the provider's author knows which title it
// resolves and which it must refuse.
func pythonFixtures() plugin.Fixtures {
	return plugin.Fixtures{
		// An entry the catalogue contains, so search must find it.
		SearchQuery: provider.Query{Title: "Synthetic Feature Alpha"},
		// The same entry by id, so details must resolve it.
		KnownRef: provider.Ref{TMDBID: 900001},
		// An id outside the catalogue, so details must answer not_found.
		MissingRef: provider.Ref{TMDBID: 900999},
		// A title the catalogue does not contain, so search must answer with no candidates.
		MissingQuery: provider.Query{Title: "no such synthetic film"},
	}
}

// pythonInterpreter locates python3, failing rather than skipping when it is absent.
//
// A skip would report success for a check that did not happen, and this test exists
// precisely because the language-independence claim needs evidence.
func pythonInterpreter(t *testing.T) string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatalf("python3 is not on PATH: %v\n"+
			"The Python reference provider is the only evidence that the provider protocol is "+
			"language independent, so a missing interpreter fails this test instead of skipping it. "+
			"Install python3 (standard library only is enough) and re-run.", err)
	}
	return python
}

// providerPath resolves the provider source and proves it is present before starting it.
func providerPath(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(providerSource)
	if err != nil {
		t.Fatalf("resolve %s: %v", providerSource, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("the Python provider source is missing: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file (mode %v)", path, info.Mode())
	}
	return path
}

// newClient builds a plugin client against a live provider, failing the test on error.
func newClient(t *testing.T, socketPath string) *plugin.Client {
	t.Helper()
	client, err := plugin.NewClient(socketPath, plugin.WithTimeout(callTimeout))
	if err != nil {
		t.Fatalf("connect to the provider at %q: %v", socketPath, err)
	}
	return client
}

// syncBuffer collects a child process's output without racing the goroutine that fills it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write implements io.Writer.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns everything written so far.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// runningProvider is one provider.py process and the output it has produced.
type runningProvider struct {
	cmd *exec.Cmd
	out *syncBuffer

	mu      sync.Mutex
	exitErr error
	exited  bool
	done    chan struct{}
}

// startProvider runs provider.py on socketPath and registers a cleanup that stops it.
func startProvider(t *testing.T, python, script, socketPath string) *runningProvider {
	t.Helper()

	out := &syncBuffer{}
	cmd := exec.Command(python, script, socketPath)
	cmd.Stdout = out
	cmd.Stderr = out
	// Unbuffered so a traceback reaches the captured output before the process dies.
	cmd.Env = append(os.Environ(), "PYTHONUNBUFFERED=1")

	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s %s: %v", python, script, err)
	}

	proc := &runningProvider{cmd: cmd, out: out, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		proc.mu.Lock()
		proc.exitErr = err
		proc.exited = true
		proc.mu.Unlock()
		close(proc.done)
	}()

	t.Cleanup(func() {
		if cmd.Process == nil {
			return
		}
		// SIGTERM is the provider's documented stop signal: it closes the listener, closes
		// its open connections and unlinks the socket.
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-proc.done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-proc.done
		}
		if t.Failed() {
			t.Logf("python provider output:\n%s", out.String())
		}
	})

	return proc
}

// exitedWith reports whether the process has finished, and with which error.
func (p *runningProvider) exitedWith() (error, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitErr, p.exited
}

// waitForHealth polls the provider's health method until it answers healthy.
//
// Polling the protocol rather than sleeping is the only readiness test that means anything
// here: a socket file appears at bind time, before the process is necessarily answering, and
// a fixed sleep is either too short on a loaded machine or wasted time everywhere else. Each
// attempt is bounded by probeTimeout so a wedged provider cannot eat the whole budget, and a
// provider that exits is reported immediately instead of after the deadline.
//
// The two steps are kept apart so a permanent defect is not retried as if the interpreter were
// merely slow: a socket that refuses a connection is "not listening yet", while a socket that
// accepts one and then cannot describe itself is a defect and fails at once.
func waitForHealth(t *testing.T, socketPath string, proc *runningProvider) {
	t.Helper()

	deadline := time.Now().Add(readinessBudget)
	var lastErr error

	for {
		if err, exited := proc.exitedWith(); exited {
			state := "without an error"
			if err != nil {
				state = "with error: " + err.Error()
			}
			t.Fatalf("the python provider exited %s before answering a health check on %q\noutput:\n%s",
				state, socketPath, proc.out.String())
		}

		conn, dialErr := net.DialTimeout("unix", socketPath, probeTimeout)
		if dialErr != nil {
			lastErr = dialErr
		} else {
			_ = conn.Close()
			lastErr = probeHealth(t, socketPath, proc)
			if lastErr == nil {
				return
			}
		}

		if time.Now().After(deadline) {
			t.Fatalf("the python provider did not answer a healthy check on %q within %s: %v\noutput:\n%s",
				socketPath, readinessBudget, lastErr, proc.out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// probeHealth performs one readiness probe against a socket known to accept connections and
// returns nil when the provider reports itself healthy.
func probeHealth(t *testing.T, socketPath string, proc *runningProvider) error {
	t.Helper()

	client, err := plugin.NewClient(socketPath, plugin.WithTimeout(probeTimeout))
	if err != nil {
		// A spent probe budget is a slow start; anything else (an invalid manifest, a foreign
		// protocol version, a malformed response) will not cure itself, so it is reported now
		// with the provider's own reason instead of after the whole readiness budget.
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the python provider accepted a connection on %q but could not describe itself, "+
				"which is a defect rather than a slow start: %v\noutput:\n%s", socketPath, err, proc.out.String())
		}
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	if health := client.Health(ctx); health.State == provider.HealthHealthy {
		return nil
	} else {
		return fmt.Errorf("health reported %q (reason %q)", health.State, health.Reason)
	}
}

// TestPythonProviderSourceIsPresent guards the two preconditions the conformance run depends
// on, so a broken checkout names the missing piece instead of failing as a protocol error.
func TestPythonProviderSourceIsPresent(t *testing.T) {
	python := pythonInterpreter(t)
	if info, err := os.Stat(python); err != nil {
		t.Fatalf("the interpreter %q on PATH is not usable: %v", python, err)
	} else if !info.Mode().IsRegular() {
		t.Fatalf("the interpreter %q is not a regular file (mode %v)", python, info.Mode())
	}
	providerPath(t)
}
