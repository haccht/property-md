package main

import (
	"fmt"
	"path"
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

// ParseVersionSpec parses -v flag values: "active", "latest", or a positive integer.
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

// ValidatePatterns checks that every glob pattern has valid path.Match syntax.
func ValidatePatterns(patterns []string) error {
	for _, p := range patterns {
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("invalid glob pattern %q: %w", p, err)
		}
	}
	return nil
}

// HasGlobMeta reports whether pattern contains any path.Match glob metacharacters.
func HasGlobMeta(pattern string) bool {
	return strings.ContainsAny(pattern, "*?[")
}

// AllExactPatterns reports whether patterns is non-empty and none contain glob metacharacters.
func AllExactPatterns(patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	for _, p := range patterns {
		if HasGlobMeta(p) {
			return false
		}
	}
	return true
}

// MatchesGroup reports whether pair matches groupFilter by exact groupId or groupName.
func MatchesGroup(pair GroupContractPair, groupFilter string) bool {
	if groupFilter == "" {
		return true
	}
	return pair.GroupID == groupFilter || pair.GroupName == groupFilter
}

// MatchPatterns returns all patterns that match propertyName.
// If patterns is empty, all properties match (returns nil, true).
func MatchPatterns(propertyName string, patterns []string) ([]string, bool) {
	if len(patterns) == 0 {
		return nil, true
	}
	var matched []string
	for _, p := range patterns {
		ok, err := path.Match(p, propertyName)
		if err == nil && ok {
			matched = append(matched, p)
		}
	}
	return matched, len(matched) > 0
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
	trimmed := strings.TrimSpace(string(body))
	return len(trimmed) > 0 && !strings.HasPrefix(trimmed, "{") && strings.Contains(trimmed, "<")
}
