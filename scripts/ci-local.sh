#!/usr/bin/env bash
#
# scripts/ci-local.sh — this repository's complete CI pipeline, run locally.
#
# CI here is LOCAL-ONLY by operator decision. There is no GitHub Actions
# workflow and no GitLab pipeline, and none should be re-added: hosted runners
# are excluded by policy. This script is the single source of truth for the
# checks that gate a change. `make ci` is a thin wrapper around it.
#
# Usage:
#   scripts/ci-local.sh [--race] [--phase1] [--verbose] [--help]
#
#   --race      Run the test stage as `go test -race ./... -count=1` instead of
#               `go test ./... -count=1`. The race build is slower.
#   --phase1    Additionally run ./test_phase1.sh. OFF by default: that suite
#               drives a real multi-endpoint SMB scan, needs live credentials and
#               a reachable share, and takes a long time. A skipped Phase 1 run
#               is reported as SKIP, never as PASS.
#   --only NAME Run only the named stage(s) instead of all of them. Accepts a
#               comma-separated list or repeated --only. Valid names: fmt, build,
#               vet, test, api-contract, python-provider, logo, shellcheck, phase1. Used by the
#               Makefile so every entry point shares this file's cache/temp
#               redirection.
#   --verbose   Echo each command before running it and print the Go environment
#               the stages will use.
#   --help      Print this usage text and exit 0.
#
# Exit codes:
#   0  every stage passed; SKIP stages do not fail the run
#   1  at least one stage failed
#   2  usage error (unknown flag)
#
# ---------------------------------------------------------------------------
# DISK SAFETY — read this before changing anything about caches or temp files.
#
# This host's root filesystem has been at 100% capacity, and a full root breaks
# the whole machine rather than just one build. Go's build cache and the temp
# files every Go command writes default to $HOME/.cache/go-build and /tmp, both
# of which live on that root filesystem. So GOCACHE, TMPDIR and GOTMPDIR are
# redirected onto the large data volume BEFORE any Go command runs, and the
# directories are created if they are missing. Never move these back, and never
# let a stage write build artefacts or large temp files to /tmp or anywhere else
# on /. The guard below hard-fails if the redirect ever points at the root file
# system, so a typo cannot silently fill it.
# ---------------------------------------------------------------------------
#
# SECRETS: this script never reads or prints config.yaml or llm.yaml. Both are
# git-ignored and hold real SMB and provider credentials. Every stage below
# touches source files only.
#
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
readonly SCRIPT_DIR
REPO_ROOT="$(cd -- "${SCRIPT_DIR}/.." && pwd -P)"
readonly REPO_ROOT

# The data volume that must absorb every build artefact and temp file.
readonly CI_CACHE_DIR="/mnt/DATA7TB/llm_catalog/gocache"
readonly CI_TMP_DIR="/mnt/DATA7TB/llm_catalog/tmp"

# Status codes recorded per stage.
readonly ST_PASS=0
readonly ST_SKIP=78

RUN_RACE=0
RUN_PHASE1=0
VERBOSE=0
ONLY_STAGES=()

# Every stage this script knows about, in the order they run by default.
readonly ALL_STAGES="fmt build vet test api-contract python-provider logo shellcheck phase1"

usage() {
	# Print the header comment block up to the first horizontal rule, stripping
	# the leading "# ". Line-number-free so edits above cannot break --help.
	awk 'NR >= 3 && /^# ---/ { exit } NR >= 3 { sub(/^# ?/, ""); print }' "${BASH_SOURCE[0]}"
}

die_usage() {
	printf 'ci-local: %s\n' "$1" >&2
	printf 'Try: scripts/ci-local.sh --help\n' >&2
	exit 2
}

# Accept "fmt,build" or repeated --only flags, and reject unknown stage names so a
# typo in the Makefile fails loudly instead of silently running nothing.
add_only_stages() {
	local spec="$1" part
	local -a parts=()
	IFS=',' read -r -a parts <<<"$spec"
	for part in "${parts[@]}"; do
		part="${part// /}"
		[ -n "$part" ] || continue
		case " ${ALL_STAGES} " in
			*" ${part} "*) ONLY_STAGES+=("$part") ;;
			*) die_usage "unknown stage for --only: ${part} (valid: ${ALL_STAGES})" ;;
		esac
	done
	return 0
}

parse_args() {
	while [ "$#" -gt 0 ]; do
		case "$1" in
			--race)
				RUN_RACE=1
				;;
			--phase1)
				RUN_PHASE1=1
				;;
			--verbose)
				VERBOSE=1
				;;
			--only)
				shift
				[ "$#" -gt 0 ] || die_usage "--only needs a stage name"
				add_only_stages "$1"
				;;
			--only=*)
				add_only_stages "${1#--only=}"
				;;
			--help | -h)
				usage
				exit 0
				;;
			*)
				die_usage "unknown argument: $1"
				;;
		esac
		shift
	done
}

# Redirect every Go build artefact and temp file onto the data volume. This must
# run before the first Go command in the script; nothing below is allowed to
# write to /tmp or to the root filesystem.
configure_disk_safety() {
	local dir path
	for dir in "$CI_CACHE_DIR" "$CI_TMP_DIR"; do
		case "$dir" in
			/ | /tmp | /tmp/* | /var/tmp | /var/tmp/*)
				printf 'ci-local: refusing to use %s — it lives on the root filesystem, which must not fill up.\n' "$dir" >&2
				exit 1
				;;
		esac
	done

	for path in "$CI_CACHE_DIR" "$CI_TMP_DIR"; do
		if ! mkdir -p -- "$path"; then
			printf 'ci-local: cannot create %s — refusing to fall back to the root filesystem.\n' "$path" >&2
			exit 1
		fi
		if [ ! -w "$path" ]; then
			printf 'ci-local: %s is not writable.\n' "$path" >&2
			exit 1
		fi
	done

	export GOCACHE="$CI_CACHE_DIR"
	export TMPDIR="$CI_TMP_DIR"
	export GOTMPDIR="$CI_TMP_DIR"
}

# --- stage bookkeeping -----------------------------------------------------

STAGE_NAMES=()
STAGE_STATUSES=()
STAGE_SECONDS=()
CUR_NAME=""
CUR_START=0
ANY_FAILED=0
ANY_SKIPPED=0

stage_begin() {
	CUR_NAME="$1"
	CUR_START=$SECONDS
	printf '\n=== %s ===\n' "$CUR_NAME"
}

stage_end() {
	local rc="$1"
	local status dur
	dur=$((SECONDS - CUR_START))
	case "$rc" in
		"$ST_PASS") status=PASS ;;
		"$ST_SKIP") status=SKIP ;;
		*) status=FAIL ;;
	esac
	STAGE_NAMES+=("$CUR_NAME")
	STAGE_STATUSES+=("$status")
	STAGE_SECONDS+=("$dur")
	if [ "$status" = "FAIL" ]; then
		ANY_FAILED=1
	fi
	if [ "$status" = "SKIP" ]; then
		ANY_SKIPPED=1
	fi
	printf -- '--- %s: %s (%ss)\n' "$CUR_NAME" "$status" "$dur"
	return 0
}

# Echo the command a stage is about to run, when --verbose is on. Stages guard
# their own commands with `|| rc=$?` so set -e never aborts the run: every stage
# must be reported so the summary is complete.
trace_cmd() {
	if [ "$VERBOSE" -eq 1 ]; then
		printf '+ %s\n' "$*"
	fi
	return 0
}

# --- stages ----------------------------------------------------------------

stage_fmt() {
	local rc=$ST_PASS offenders n_go
	stage_begin "gofmt (tracked .go files)"

	if ! command -v gofmt >/dev/null 2>&1; then
		printf 'gofmt not found on PATH\n'
		stage_end 1
		return 0
	fi

	if git -C "$REPO_ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
		n_go=$(git -C "$REPO_ROOT" ls-files -- '*.go' | wc -l)
		if [ "$n_go" -eq 0 ]; then
			printf 'no tracked .go files to check\n'
			stage_end "$ST_SKIP"
			return 0
		fi
		trace_cmd "git ls-files -z -- '*.go' | xargs -0 -r gofmt -l"
		offenders=$(git -C "$REPO_ROOT" ls-files -z -- '*.go' | xargs -0 -r gofmt -l) || rc=$?
	else
		printf 'warning: not a git work tree; checking every .go file on disk\n'
		trace_cmd "find . -name '*.go' ... | xargs -0 -r gofmt -l"
		offenders=$(find "$REPO_ROOT" -name '*.go' \
			-not -path '*/.git/*' -not -path '*/submodules/*' -print0 |
			xargs -0 -r gofmt -l) || rc=$?
	fi

	if [ "$rc" -ne 0 ]; then
		printf 'gofmt failed to run\n'
		stage_end 1
		return 0
	fi

	if [ -n "$offenders" ]; then
		printf 'unformatted files:\n'
		printf '%s\n' "$offenders" | sed 's/^/  /'
		printf 'fix with: gofmt -w <file>\n'
		stage_end 1
		return 0
	fi

	printf 'all tracked .go files are gofmt-clean\n'
	stage_end "$ST_PASS"
}

stage_build() {
	local rc=$ST_PASS
	stage_begin "go build"
	trace_cmd "go build ./..."
	go build ./... || rc=$?
	if [ "$rc" -eq 0 ]; then
		printf 'build ok\n'
	fi
	stage_end "$rc"
}

stage_vet() {
	local rc=$ST_PASS
	stage_begin "go vet"
	trace_cmd "go vet ./..."
	go vet ./... || rc=$?
	if [ "$rc" -eq 0 ]; then
		printf 'vet ok\n'
	fi
	stage_end "$rc"
}

stage_test() {
	local rc=$ST_PASS
	if [ "$RUN_RACE" -eq 1 ]; then
		stage_begin "go test (race)"
		trace_cmd "go test -race ./... -count=1"
		go test -race ./... -count=1 || rc=$?
	else
		stage_begin "go test"
		trace_cmd "go test ./... -count=1"
		go test ./... -count=1 || rc=$?
	fi
	if [ "$rc" -eq 0 ]; then
		printf 'tests passed\n'
	fi
	stage_end "$rc"
}

stage_python_provider() {
	local rc=$ST_PASS
	local -a go_args=(test)
	stage_begin "python reference provider conformance"

	# Not a SKIP: this stage is the only evidence that the provider protocol is
	# language independent, and a skipped stage proves nothing. A host without an
	# interpreter fails the run so the missing proof is visible.
	if ! command -v python3 >/dev/null 2>&1; then
		printf 'python3 is not on PATH, so the Python reference provider could NOT be verified.\n'
		printf 'This fails instead of skipping: the non-Go provider is the only evidence that the\n'
		printf 'socket protocol is language independent. Install python3 (stdlib only suffices).\n'
		stage_end 1
		return 0
	fi

	trace_cmd "python3 --version"
	python3 --version || rc=$?
	if [ "$rc" -ne 0 ]; then
		stage_end "$rc"
		return 0
	fi

	# The test starts provider.py as a real subprocess on a real Unix socket,
	# waits for it by polling the health method, and runs pkg/plugin's conformance
	# suite against it. -v so every conformance check is named in the log.
	if [ "$RUN_RACE" -eq 1 ]; then
		go_args+=(-race)
	fi
	go_args+=(./examples/providers/python/ -count=1 -v)

	trace_cmd "go ${go_args[*]}"
	go "${go_args[@]}" || rc=$?
	if [ "$rc" -eq 0 ]; then
		printf 'the Python provider passes the same conformance suite as the Go reference host\n'
	fi
	stage_end "$rc"
}

# The API contract is executable, not documentation: this stage fails when a route exists in
# the router but not in api/openapi.yaml, or the reverse, and when response shapes drift. A
# contract nobody checks decays faster than prose because it looks authoritative while wrong.
stage_api_contract() {
	local rc=$ST_PASS
	stage_begin "api contract drift"

	trace_cmd "go test ./internal/apicontract/"
	go test ./internal/apicontract/ -count=1 || rc=$?

	stage_end "$rc"
	return 0
}

# The README logo is an asset, and assets rot quietly: a re-encode drops the alpha channel, a
# resize changes the aspect ratio, a rename breaks the link. This stage measures it instead of
# trusting it.
stage_logo() {
	local rc=$ST_PASS
	stage_begin "readme logo"

	if ! command -v python3 >/dev/null 2>&1; then
		printf 'python3 is not on PATH, so the logo could NOT be verified.\n'
		stage_end 1
		return 0
	fi
	if ! python3 -c 'import PIL' >/dev/null 2>&1; then
		printf 'Pillow (python3-pil) is not installed, so the logo could NOT be verified.\n'
		printf 'This SKIPs rather than failing: the image checks are deterministic and cheap, but the\n'
		printf 'dependency is not required to build or run the catalogue. Install python3-pil to run it.\n'
		stage_end 0
		SKIPPED_STAGES+=("readme logo")
		ANY_SKIPPED=1
		return 0
	fi

	trace_cmd "python3 scripts/verify-logo.py"
	python3 scripts/verify-logo.py || rc=$?

	stage_end "$rc"
	return 0
}

stage_shellcheck() {
	local rc=$ST_PASS
	local -a targets=()
	local f
	stage_begin "shellcheck"

	if ! command -v shellcheck >/dev/null 2>&1; then
		printf 'SKIP: shellcheck is not installed on this host — shell scripts were NOT checked.\n'
		stage_end "$ST_SKIP"
		return 0
	fi

	for f in test_phase1.sh catalog-scan; do
		if [ -f "${REPO_ROOT}/${f}" ]; then
			targets+=("$f")
		else
			printf 'note: %s not present, skipping it\n' "$f"
		fi
	done

	if [ "${#targets[@]}" -eq 0 ]; then
		printf 'SKIP: none of the expected shell scripts exist.\n'
		stage_end "$ST_SKIP"
		return 0
	fi

	trace_cmd "shellcheck -- ${targets[*]}"
	shellcheck -- "${targets[@]}" || rc=$?
	if [ "$rc" -eq 0 ]; then
		printf 'shellcheck clean: %s\n' "${targets[*]}"
	fi
	stage_end "$rc"
}

stage_phase1() {
	local rc=$ST_PASS
	stage_begin "phase1 suite (test_phase1.sh)"

	if [ "$RUN_PHASE1" -ne 1 ]; then
		printf 'SKIP: --phase1 was not given, so test_phase1.sh did NOT run.\n'
		printf '      That suite needs a live SMB share and real credentials; it is\n'
		printf '      off by default and this SKIP is not a pass — nothing was tested.\n'
		stage_end "$ST_SKIP"
		return 0
	fi

	if [ ! -f "${REPO_ROOT}/test_phase1.sh" ]; then
		printf 'test_phase1.sh not found\n'
		stage_end 1
		return 0
	fi

	trace_cmd "./test_phase1.sh"
	./test_phase1.sh || rc=$?
	stage_end "$rc"
}

# --- stage dispatch --------------------------------------------------------

run_stage_by_name() {
	case "$1" in
		fmt) stage_fmt ;;
		build) stage_build ;;
		vet) stage_vet ;;
		test) stage_test ;;
		api-contract) stage_api_contract ;;
		python-provider) stage_python_provider ;;
		logo) stage_logo ;;
		shellcheck) stage_shellcheck ;;
		phase1) stage_phase1 ;;
		*) die_usage "unknown stage: $1" ;;
	esac
}

# --- summary ---------------------------------------------------------------
summary() {
	local i
	printf '\n===== CI SUMMARY =====\n'
	printf '%-32s %-6s %s\n' "STAGE" "RESULT" "TIME"
	for i in "${!STAGE_NAMES[@]}"; do
		printf '%-32s %-6s %ss\n' "${STAGE_NAMES[$i]}" "${STAGE_STATUSES[$i]}" "${STAGE_SECONDS[$i]}"
	done

	if [ "$ANY_SKIPPED" -eq 1 ]; then
		printf '\nSKIP means the check did not run; it is not evidence of a pass.\n'
	fi

	if [ "$ANY_FAILED" -eq 1 ]; then
		printf '\nRESULT: FAIL — at least one stage failed.\n' >&2
		return 1
	fi

	printf '\nRESULT: PASS — every stage that ran passed.\n'
	return 0
}

main() {
	parse_args "$@"
	command -v go >/dev/null 2>&1 || {
		printf 'ci-local: go is not on PATH\n' >&2
		exit 1
	}

	# Disk safety first: nothing may run a Go command before this.
	configure_disk_safety

	cd -- "$REPO_ROOT"

	local -a chosen=()
	if [ "${#ONLY_STAGES[@]}" -eq 0 ]; then
		# shellcheck disable=SC2206 # deliberate word splitting of a fixed list
		chosen=(${ALL_STAGES})
	else
		chosen=("${ONLY_STAGES[@]}")
	fi

	printf 'llm-catalog local CI\n'
	printf '  repo:     %s\n' "$REPO_ROOT"
	printf '  GOCACHE:  %s\n' "$GOCACHE"
	printf '  TMPDIR:   %s\n' "$TMPDIR"
	printf '  GOTMPDIR: %s\n' "$GOTMPDIR"
	printf '  race:     %s\n' "$([ "$RUN_RACE" -eq 1 ] && echo on || echo off)"
	printf '  phase1:   %s\n' "$([ "$RUN_PHASE1" -eq 1 ] && echo on || echo 'off (skipped)')"
	printf '  stages:   %s\n' "${chosen[*]}"

	if [ "$VERBOSE" -eq 1 ]; then
		printf '  go:       %s\n' "$(go version)"
	fi

	local stage
	for stage in "${chosen[@]}"; do
		run_stage_by_name "$stage"
	done

	summary
}

main "$@"
