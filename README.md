# property-md

A standalone Go CLI tool to download Akamai Property Manager XML metadata via Akamai EdgeGrid PAPI.

## Features

- **EdgeGrid Authentication**:
  - Reads credentials directly from EdgeGrid file.
- **Optional Account Switch Key**:
  - Supports `--key`.
- **Flexible Version Selection (`-V`)**:
  - `active` (default): Active version on the selected network (`-n production` or `-n staging`).
  - `latest`: Latest version of each matched property.
  - `<number>` (e.g. `121`): Specific property version number.
- **Fast Account-Wide Discovery**:
  - Uses `GET /papi/v1/hostnames` (server-side `*` wildcard filtering, optional `groupId`, paginated across the account) without scanning every group.
  - Supports `-g` / `--group`: passes `grp_*` IDs directly to `/papi/v1/hostnames`, or resolves exact group names via `GET /papi/v1/groups`.
  - Exact arguments that do not match an active hostname automatically fall back to `POST /papi/v1/search/find-by-value` (`propertyName`).
  - Omitting positional arguments targets all active properties in the account.
- **Built-in Rate-Limit Protection**:
  - Proactively paces requests at 1.5 req/s (90 req/min, burst 10) to stay under Akamai PAPI's 100 req/min sustained limit; fails fast on HTTP `429` without retrying.
- **Output Modes**:
  - `-d <dir>` (default `.`): Save `<property>_v<ver>.xml` (or `.json` with `--json`) into a directory (works for single or multiple matches).
  - `-o -`: Write XML (or JSON) directly to `stdout` for piping (concatenates outputs when multiple properties match).
  - `-o <file>`: Write output to a specific file path.
  - `--json` (`-j`): Download Property Manager Rule Tree JSON (`/rules`) instead of compiled Edge Metadata XML.
  - `--list` (`-l`): List matched property names and versions to `stdout` without downloading (`<property> v<ver>`, or JSON array with `-j`).
- **Concurrent Downloads & Clean Terminal UX**:
  - Configurable worker pool (`-w`).

## Build

```bash
go build -o property-md .
```

Or install into `$GOBIN`:

```bash
go install .
```

## Usage

```text
Usage: property-md [OPTIONS] [PROPERTY_OR_GLOB...]
```

### Options

| Flag | Long Flag | Default | Description |
| :--- | :--- | :--- | :--- |
| `-s` | `--section` | `default` | Section name in `.edgerc` |
| `-k` | `--key` | *(unset)* | Account Switch Key (optional; e.g. `A-BC-1234567:1-2ABC`) |
| `-e` | `--edgerc` | `~/.edgerc` | Path to `.edgerc` file |
| `-g` | `--group` | *(unset)* | Filter by group ID (`grp_...`) or exact group name |
| `-n` | `--network` | `production` | Target network: `production` or `staging` (used with `-V active`) |
| `-V` | `--version` | `active` | Target version: `active`, `latest`, or a positive integer (e.g. `10`) |
| `-o` | `--output` | *(unset)* | Output file path for a single property, or `-` for `stdout` (mutually exclusive with `-d`) |
| `-d` | `--output-dir` | `.` | Output directory for downloaded files |
| `-j` | `--json` | `false` | Download Property Manager Rule Tree as JSON instead of XML metadata |
| `-l` | `--list` | `false` | List matched property names and versions without downloading |
| `-w` | `--workers` | `4` | Number of concurrent download workers |
| | `--timeout` | `2m0s` | HTTP request timeout (e.g. `60s`, `2m`) |
| `-v` | `--verbose` | `false` | Enable verbose timestamped logging to `stderr` (disables progress bar) |
| `-h` | `--help` | - | Show help message and exit |

## Examples

Download active production XML for a single property into the current directory (`./app.example.com_v<ver>.xml`):

```bash
property-md -s default app.example.com
```

Download a specific version on staging with an Account Switch Key:

```bash
property-md -s default -k "$EDGEGRID_ACCOUNT_KEY" -n staging -V 121 app.example.com
```

Pipe XML directly to `xmllint`:

```bash
property-md -s default -o - app.example.com | xmllint --format -
```

Save a single property to a custom file path:

```bash
property-md -s default -o /path/to/custom.xml app.example.com
```

Download the latest version of multiple properties matching globs into a directory:

```bash
property-md -s default -d ./out -V latest "*.example.com" www.example.org
```

Run with verbose logging:

```bash
property-md -s default --verbose -d ./out "*.example.com"
```
