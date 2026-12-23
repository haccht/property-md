package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type VersionMode int

const (
	VersionProduction VersionMode = iota
	VersionStaging
	VersionLatest
	VersionExplicit
)

type VersionSpec struct {
	Mode     VersionMode
	Explicit int
}

func (v VersionSpec) String() string {
	switch v.Mode {
	case VersionProduction:
		return "production"
	case VersionStaging:
		return "staging"
	case VersionLatest:
		return "latest"
	case VersionExplicit:
		return strconv.Itoa(v.Explicit)
	default:
		return "unknown"
	}
}

var invalidFilenameChars = regexp.MustCompile(`[/:*?"<>|\\ ]`)

// ParseVersionSpec parses -V (--version) flag values: "production", "staging", "latest", or a positive integer (with optional "v" prefix, e.g. 10 or v10).
// Common shorthand aliases (e.g. prod/prd/p, stage/stag/stg/s) are also accepted.
func ParseVersionSpec(raw string) (VersionSpec, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	switch s {
	case "", "production", "prod", "prd", "p":
		return VersionSpec{Mode: VersionProduction}, nil
	case "staging", "stage", "stag", "stg", "s":
		return VersionSpec{Mode: VersionStaging}, nil
	case "latest":
		return VersionSpec{Mode: VersionLatest}, nil
	default:
		numStr := strings.TrimPrefix(s, "v")
		if strings.HasPrefix(numStr, "+") {
			return VersionSpec{}, fmt.Errorf("invalid version %q: must be 'production', 'staging', 'latest', or a positive integer", raw)
		}
		n, err := strconv.Atoi(numStr)
		if err != nil || n <= 0 {
			return VersionSpec{}, fmt.Errorf("invalid version %q: must be 'production', 'staging', 'latest', or a positive integer", raw)
		}
		return VersionSpec{Mode: VersionExplicit, Explicit: n}, nil
	}
}

// HasWildcard reports whether pattern contains the server-side wildcard character '*'.
func HasWildcard(pattern string) bool {
	return strings.Contains(pattern, "*")
}

// ResolveVersion determines the target version for a property based on VersionSpec.
func ResolveVersion(prop PropertyItem, spec VersionSpec) (int, bool) {
	switch spec.Mode {
	case VersionProduction:
		if prop.ProductionVersion != nil {
			return *prop.ProductionVersion, true
		}
		return 0, false
	case VersionStaging:
		if prop.StagingVersion != nil {
			return *prop.StagingVersion, true
		}
		return 0, false
	case VersionLatest:
		if prop.LatestVersion != nil {
			return *prop.LatestVersion, true
		}
		return 0, false
	case VersionExplicit:
		return spec.Explicit, true
	default:
		return 0, false
	}
}

// SafeFilename returns a filesystem-safe filename for a property, version, and extension (e.g. "xml" or "json").
func SafeFilename(propertyName string, version int, ext string) string {
	safe := invalidFilenameChars.ReplaceAllString(propertyName, "_")
	return fmt.Sprintf("%s_v%d.%s", safe, version, ext)
}

// IsXMLResponse performs a lightweight check that the response body is XML rather than JSON/empty.
func IsXMLResponse(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) > 0 && !bytes.HasPrefix(trimmed, []byte("{")) && bytes.Contains(trimmed, []byte("<"))
}
