# AGENTS.md

Guidelines for AI coding agents working on `property-md`.

## Project Overview

`property-md` is a standalone Go CLI tool that downloads Akamai Property Manager XML metadata via Akamai EdgeGrid PAPI.

### Repository Layout

- `main.go` — CLI flag parsing (`pflag`), generic worker pool (`runPool`), property discovery, and download orchestration.
- `ui.go` — Thread-safe `stderr` logger, TTY detection, progress bar constructors, and byte formatting.
- `papi.go` — Akamai EdgeGrid HTTP client (`net/http` + `akamai/AkamaiOPEN-edgegrid-golang/v10/pkg/edgegrid`).
- `filter.go` — Pure functions for `-v` / `-n` parsing, glob validation/matching (`path.Match`), version resolution, XML validation, and filename sanitization.
- `go.mod` / `go.sum` — Go module dependencies (`edgegrid-golang/v10`, `spf13/pflag`, `schollz/progressbar/v3`).

## Build & Verification

```bash
go vet ./...
go build -o property-md .
./property-md -h
```

## Design Conventions & Invariants

1. **CLI Flag Parser**:
   - Use `github.com/spf13/pflag` to preserve flag declaration order.
   - `-v` is reserved for `--version`; verbose logging uses the long-only flag `--verbose`.
   - `-o` / `--output` and `-d` / `--output-dir` are mutually exclusive (enforced via `fs.Changed`).
   - `-d` defaults to `.` (current directory) and supports both single and multiple matched properties.
   - `-o <file>` requires **exactly 1** matched property (fail before downloading if 2+ match); `-o -` (`stdout`) supports single or multiple matches by concatenating each payload under a `sync.Mutex` (unordered).
   - `-j` / `--json` switches downloads from compiled Edge Metadata XML (`/versions/{ver}`) to Property Manager Rule Tree JSON (`/versions/{ver}/rules`) with `.json` filenames.
2. **Account Switch Key (`-k` / `--key`)**:
   - Optional. When unset/empty, `accountSwitchKey` MUST NOT be added to API query parameters.
3. **Property Discovery, Glob Matching & Group Filter (`-g`)**:
   - When all positional arguments are exact property names (no `*`, `?`, `[`) and `-g` is unset, use the fast path (`POST /papi/v1/search/find-by-value`) and skip `/papi/v1/groups`.
   - When globs, no arguments, or `-g` are used, fetch `/papi/v1/groups`, filter by `-g` (exact match on `groupId` or `groupName`), and scan properties concurrently with `-w` workers.
   - Validate all glob patterns upfront before making API calls; warn on any pattern that matches no properties.
4. **Rate-Limit Handling**:
   - Proactively pace outgoing PAPI requests via a token bucket (1.5 req/s = 90 req/min, burst 10) to stay under Akamai PAPI's 100 req/min sustained limit.
   - Do **not** auto-retry on HTTP `429`; fail fast and surface `ErrRateLimited` with rate-limit response header details.
5. **Streams, Logging & Progress Bar**:
   - `stdout` is strictly reserved for XML payload output (`-o -`). Never write logs or progress output to `stdout`.
   - All logs go to `stderr` with format `YYYY-MM-DD HH:MM:SS [LEVEL]` where `[LEVEL]` is left-aligned in a 7-char field (`[INFO] `, `[WARN] `, `[ERROR]`)—no spaces inside brackets.
   - `[INFO]` logs are emitted only when `--verbose` is set; `[WARN]` and `[ERROR]` are always emitted to `stderr` (clearing any active progress bar first).
   - Progress bar (`github.com/schollz/progressbar/v3`) is shown only when `!verbose && outputFile != "-" && isStderrTTY()` so it never interleaves with downstream pipe output (e.g. `jq`).
   - Display `Access Token` (not `.edgerc` section or file path) and `Property` (not `Filter`) in startup verbose logs, and log discovered group/contract pairs.
