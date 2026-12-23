# AGENTS.md

Guidelines for AI coding agents working on `property-md`.

## Project Overview

`property-md` is a standalone Go CLI tool that downloads Akamai Property Manager XML metadata via Akamai EdgeGrid PAPI.

### Repository Layout

- `main.go` — CLI flag parsing (`pflag`), generic worker pool (`runPool`), property discovery, and download orchestration.
- `ui.go` — Thread-safe `stderr` logger, TTY detection, progress bar constructors, and byte formatting.
- `papi.go` — Akamai EdgeGrid HTTP client (`net/http` + `akamai/AkamaiOPEN-edgegrid-golang/v10/pkg/edgegrid`).
- `filter.go` — Pure functions for `-V` parsing, wildcard detection, version resolution, XML validation, and filename sanitization.
- `go.mod` / `go.sum` — Go module dependencies (`edgegrid-golang/v10`, `spf13/pflag`, `schollz/progressbar/v3`).

## Build & Verification

```bash
go test ./...
go vet ./...
go build -o property-md .
./property-md -h
```

## Design Conventions & Invariants

1. **CLI Flag Parser**:
   - Use `github.com/spf13/pflag` to preserve flag declaration order.
   - `-v` is for `--verbose`; `-V` is for `--version` (`production` default, `staging`, `latest`, or `<N>`, plus shorthand aliases like `prod`/`prd`/`p` and `stage`/`stag`/`stg`/`s`); `--timeout` configures per-request HTTP timeout (default `120s`).
   - `-o` / `--output` and `-d` / `--output-dir` are mutually exclusive (enforced via `fs.Changed`).
   - `-d` defaults to `.` (current directory) and supports both single and multiple matched properties.
   - `-o <file>` requires **exactly 1** matched property (fail before downloading if 2+ match); `-o -` (`stdout`) supports single or multiple matches by concatenating each payload under a `sync.Mutex` (unordered).
   - `-j` / `--json` switches downloads from compiled Edge Metadata XML (`/versions/{ver}`) to Property Manager Rule Tree JSON (`/versions/{ver}/rules`) with `.json` filenames.
   - `-l` / `--list` lists matched properties and their `PROD` / `STAG` / `LATEST` versions to `stdout` without downloading (aligned table with `PROPERTY  PROD  STAG  LATEST` header and `-` for missing versions, or JSON array with nullable `productionVersion`/`stagingVersion`/`latestVersion` when combined with `-j`); ignores `-V`/`-o`/`-d` and disables progress bar.
2. **Account Switch Key (`-k` / `--key`)**:
   - Optional. When unset/empty, `accountSwitchKey` MUST NOT be added to API query parameters.
3. **Property Discovery (`GET /papi/v1/hostnames` + `find-by-value` fallback)**:
   - Use `GET /papi/v1/hostnames` (paginated, with server-side `*` wildcard on `hostname`, optional `groupId`, and `network` filter when downloading with `-V production` / `-V staging`; no `network` filter in `-l` mode) for all discovery, including wildcard queries and zero-argument full-account runs.
   - For `-g` / `--group`: if the value starts with `grp_`, pass it directly as `groupId` to `/papi/v1/hostnames`; otherwise resolve exact `groupName` via `GET /papi/v1/groups`.
   - When an exact argument (no `*`) returns 0 matches from `/papi/v1/hostnames`, fall back to `POST /papi/v1/search/find-by-value` (`propertyName`), still filtering by resolved `groupId`(s) when `-g` is set.
   - Resolve versions in batches via `GET /papi/v1/properties?groupId=...&contractId=...` per unique `(groupId, contractId)` (skip when downloading with `-V <N>` or when version info already came from `find-by-value`; always resolve in `-l` mode when version info is absent).
   - Do not reintroduce multi-group scanning (`/papi/v1/groups`).
4. **Rate-Limit Handling**:
   - Proactively pace outgoing PAPI requests via a token bucket (1.5 req/s = 90 req/min, burst 10) to stay under Akamai PAPI's 100 req/min sustained limit.
   - Do **not** auto-retry on HTTP `429`; fail fast and surface `ErrRateLimited` with rate-limit response header details.
5. **Streams, Logging & Progress Bar**:
   - `stdout` is strictly reserved for XML payload output (`-o -`) and `-l` list output. Never write logs or progress output to `stdout`.
   - All logs go to `stderr` with format `YYYY-MM-DD HH:MM:SS [LEVEL]` where `[LEVEL]` is left-aligned in a 7-char field (`[INFO] `, `[WARN] `, `[ERROR]`)—no spaces inside brackets.
   - `[INFO]` logs are emitted only when `--verbose` is set; `[WARN]` and `[ERROR]` are always emitted to `stderr` (clearing any active progress bar first).
   - Progress bar (`github.com/schollz/progressbar/v3`) is shown only when `!verbose && !listOnly && outputFile != "-" && isStderrTTY()` so it never interleaves with downstream pipe output (e.g. `jq`).
   - Display `Access Token`, `Version` (`production` / `staging` / `latest` / `v<N>`, omitted in `-l` mode), `Filter`, `Format` (`xml` / `json` / `list` / `list (json)`), and omit optional lines (`Account Key`, `Group`) when unset.
