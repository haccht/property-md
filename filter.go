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
	VersionActive VersionMode = iota
	VersionLatest
	VersionExplicit
)

type VersionSpec struct {
	Mode     VersionMode
	Explicit int
}

func (v VersionSpec) String() string {
	switch v.Mode {
	case VersionActive:
		return "active"
	case VersionLatest:
		return "latest"
	case VersionExplicit:
		return strconv.Itoa(v.Explicit)
	default:
		return "unknown"
	}
}

var invalidFilenameChars = regexp.MustCompile(`[/:*?"<>|\\ ]`)

// ParseVersionSpec parses -V (--version) flag values: "active", "latest", or a positive integer.
func ParseVersionSpec(raw string) (VersionSpec, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	switch s {
	case "", "active":
		return VersionSpec{Mode: VersionActive}, nil
	case "latest":
		return VersionSpec{Mode: VersionLatest}, nil
	default:
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return VersionSpec{}, fmt.Errorf("invalid version %q: must be 'active', 'latest', or a positive integer", raw)
		}
		return VersionSpec{Mode: VersionExplicit, Explicit: n}, nil
	}
}

// ParseNetwork validates and normalizes the -n flag value ("production" or "staging").
func ParseNetwork(raw string) (string, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	switch s {
	case "production", "staging":
		return s, nil
	default:
		return "", fmt.Errorf("invalid network %q: must be 'production' or 'staging'", raw)
	}
}

// HasWildcard reports whether pattern contains the server-side wildcard character '*'.
func HasWildcard(pattern string) bool {
	return strings.Contains(pattern, "*")
}

// ResolveVersion determines the target version for a property based on VersionSpec and network.
func ResolveVersion(prop PropertyItem, spec VersionSpec, network string) (int, bool) {
	switch spec.Mode {
	case VersionActive:
		if network == "staging" {
			if prop.StagingVersion != nil {
				return *prop.StagingVersion, true
			}
			return 0, false
		}
		if prop.ProductionVersion != nil {
			return *prop.ProductionVersion, true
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
