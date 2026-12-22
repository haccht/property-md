# AGENTS.md

Guidelines for AI coding agents working on `property-md`.

## Project Overview

`property-md` is a standalone Go CLI tool that downloads Akamai Property Manager XML metadata via Akamai EdgeGrid PAPI.

### Repository Layout

- `main.go` — CLI flag parsing (`pflag`), logging, progress bar integration, worker-pool orchestration, and output writing.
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
   - `-o` (`<file>` or `-` for `stdout`) requires **exactly 1** matched property; fail before downloading if 2+ properties match.
2. **Account Switch Key (`-k` / `--key`)**:
   - Optional. When unset/empty, `accountSwitchKey` MUST NOT be added to API query parameters.
3. **Positional Arguments & Glob Matching**:
   - Zero positional arguments means match all properties (`*`).
   - Multiple property names or glob patterns are supported using `path.Match` (so `*` matches across `.` in hostnames).
   - Validate glob patterns upfront before making API calls; warn on any pattern that matches no properties.
4. **Streams, Logging & Progress Bar**:
   - `stdout` is strictly reserved for XML payload output (`-o -`). Never write logs or progress output to `stdout`.
   - All logs go to `stderr` with format `YYYY-MM-DD HH:MM:SS [LEVEL]` where `[LEVEL]` is left-aligned in a 7-char field (`[INFO] `, `[WARN] `, `[ERROR]`)—no spaces inside brackets.
   - `[INFO]` logs are emitted only when `--verbose` is set; `[WARN]` and `[ERROR]` are always emitted to `stderr` (clearing any active progress bar first).
   - Progress bar (`github.com/schollz/progressbar/v3`) is shown only when `!verbose && isStderrTTY()`, and cleared on finish when `-o -` is used.
   - Display `Access Token` (not `.edgerc` section or file path) and `Property` (not `Filter`) in startup verbose logs, and log discovered group/contract pairs.
