# property-md

A standalone Go CLI tool to download Akamai Property Manager XML metadata via Akamai EdgeGrid PAPI.

## Features

- **EdgeGrid Authentication**:
  - Reads credentials directly from EdgeGrid file.
- **Optional Account Switch Key**:
  - Supports `--key`.
- **Flexible Version Selection (`-V`)**:
  - `production` (default): Active version on the production network.
  - `staging`: Active version on the staging network.
  - `latest`: Latest version of each matched property.
  - `<number>` (e.g. `121`): Specific property version number.
- **Search Modes (Hostname vs. Property Name)**:
  - **Hostname search (default)**: Uses `GET /papi/v1/hostnames` (fast, account-wide, server-side `*` wildcard filtering, optional `-g` / `--group`). **Note: Only active hostnames are matched — inactive properties (never activated or deactivated on both networks) will not appear in this mode.**
  - **Property name search (`-p` / `--property`)**: Searches by property name and **includes inactive properties**. Exact names use `POST /papi/v1/search/find-by-value`; `*` wildcards or zero-argument runs scan `GET /papi/v1/properties` per group (combine with `-g` to limit scope; a warning is shown when scanning many groups without `-g`).
  - Omitting positional arguments targets all active hostnames (or all properties when `-p` is set).
- **Built-in Rate-Limit Protection**:
  - Proactively paces requests at 1.5 req/s (90 req/min, burst 10) to stay under Akamai PAPI's 100 req/min sustained limit; fails fast on HTTP `429` without retrying.
- **Output Modes**:
  - `-d <dir>` (default `.`): Save `<property>_v<ver>.xml` (or `.json` with `--json`) into a directory (works for single or multiple matches).
  - `-o -`: Write XML (or JSON) directly to `stdout` for piping (concatenates outputs when multiple properties match).
  - `-o <file>`: Write output to a specific file path.
  - `--json` (`-j`): Download Property Manager Rule Tree JSON (`/rules`) instead of compiled Edge Metadata XML.
  - `--list` (`-l`): List matched properties and their `PROD` / `STAG` / `LATEST` versions to `stdout` without downloading (table with headers, or JSON array with `-j`).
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
Usage: property-md [OPTIONS] [HOSTNAME_OR_PROPERTY...]
```

### Options

| Flag | Long Flag | Default | Description |
| :--- | :--- | :--- | :--- |
| `-s` | `--section` | `default` | Section name in `.edgerc` |
| `-k` | `--key` | *(unset)* | Account Switch Key (optional; e.g. `A-BC-1234567:1-2ABC`) |
| `-e` | `--edgerc` | `~/.edgerc` | Path to `.edgerc` file |
| `-g` | `--group` | *(unset)* | Filter by group ID (`grp_...`) or exact group name |
| `-p` | `--property` | `false` | Search by property name instead of active hostname (includes inactive properties) |
| `-V` | `--version` | `production` | Target version: `production`, `staging`, `latest`, or a positive integer (e.g. `10`) |
| `-o` | `--output` | *(unset)* | Output file path for a single property, or `-` for `stdout` (mutually exclusive with `-d`) |
| `-d` | `--output-dir` | `.` | Output directory for downloaded files |
| `-j` | `--json` | `false` | Download Property Manager Rule Tree as JSON instead of XML metadata |
| `-l` | `--list` | `false` | List matched property names and versions without downloading |
| `-w` | `--workers` | `4` | Number of concurrent download workers |
| | `--timeout` | `2m0s` | HTTP request timeout (e.g. `60s`, `2m`) |
| `-v` | `--verbose` | `false` | Enable verbose timestamped logging to `stderr` (disables progress bar) |
| `-h` | `--help` | - | Show help message and exit |

## Examples

Download active production XML for a single active hostname into the current directory (`./app.example.com_v<ver>.xml`):

```bash
property-md -s default app.example.com
```

Download the active staging version with an Account Switch Key:

```bash
property-md -s default -k "$EDGEGRID_ACCOUNT_KEY" -V staging app.example.com
```

Pipe XML directly to `xmllint`:

```bash
property-md -s default -o - app.example.com | xmllint --format -
```

Save a single property to a custom file path:

```bash
property-md -s default -o /path/to/custom.xml app.example.com
```

Download the latest version of multiple active hostnames matching wildcards into a directory:

```bash
property-md -s default -d ./out -V latest "*.example.com" www.example.org
```

List properties by property name (including inactive properties) with wildcard matching inside a group:

```bash
property-md -s default -p -g "My Group" -l "my-prop-*"
```

Run with verbose logging:

```bash
property-md -s default --verbose -d ./out "*.example.com"
```
