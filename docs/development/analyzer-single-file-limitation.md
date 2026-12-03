# Analyzer limitation: single-file type-checking

**Status:** diagnosed with a reproducing command. This is a property of the lint/LSP
pipeline in use, not a defect in this codebase.

## Symptom

The in-editor diagnostics report errors such as:

```
pkg/sdk/client.go:181:48: undefined: Health
pkg/sdk/client.go:182:10: undefined: Health
```

and, earlier, in other packages:

```
internal/api/v1/providers.go:  undefined: provider.Registry, provider.View, provider.ErrNotRegistered
pkg/plugin/server.go:          undefined: provider.ErrUnsupported
internal/providers/register.go: undefined: searchOutcome, ...
```

Every reported symbol is defined in a **different file of the same package** (or in a
sibling package that is incomplete when the file is analysed alone).

## Root cause

The diagnostics type-check a file in **single-file mode** (`go build file.go`) instead of
building the package. In single-file mode, Go compiles only the named file, so any symbol
declared in a sibling file of the same package is genuinely undefined *from that file's
view*.

Reproduction:

```bash
$ go build pkg/sdk/client.go          # single-file mode
# command-line-arguments
pkg/sdk/client.go:181:48: undefined: Health     # defined in types.go
pkg/sdk/client.go:182:10: undefined: Health

$ go build ./pkg/sdk/                 # whole-package mode
$ echo $?
0
```

The identical line numbers appear in both the analyzer output and single-file mode, which is
what identifies the mechanism.

## How to tell a real error from this artifact

Three independent authorities all disagree with the artifact:

1. `go build ./...` — whole-package compilation.
2. `go vet ./...` — whole-package analysis.
3. `gopls check <files>` — a language server that loads whole packages.

If all three are clean and the only complaint is about a symbol that exists in a sibling
file, it is this artifact.

Confirm the specific case in one command:

```bash
go build <the file>     # reproduces the artifact
go build <the package>  # clean => the package is fine
```

## Why it is not "fixed" in code

The apparent cure would be to move every referenced type into the file that uses it, or to
merge a package into one large file. Both are worse than the artifact: they trade a real
design property (a package is the unit of compilation, and a type belongs where it is
documented) for the benefit of a tool that is loading the wrong unit.

The honest resolution is to record the diagnosis so nobody re-investigates it, and to trust
whole-package builds as the authority.

## Rule for future sessions

Before acting on an `undefined: X` diagnostic in this repository:

```bash
go build ./<the package>/    # if this exits 0, the diagnostic is this artifact
```

Do not restructure working code to silence single-file diagnostics.

## Note on unrelated advisories

Some advisories in the same pipeline are heuristic and expected to be noise here:

- `fmt.Fprintf(&builder, ...)` reported as `fmt.Println` — it writes to a `strings.Builder`,
  not to stdout.
- `time.Sleep` in retry/backoff code reported as a "test sleep" — it is production backoff.
- `context.Background()` in tests and in `main` signal wiring — correct at those roots.
- `_ = tx.Rollback()` reported as an ignored call result — discarding a rollback error after
  a failed write is intentional; the original error is the one that matters.
