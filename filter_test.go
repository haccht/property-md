package main

import "testing"

func intPtr(v int) *int {
	return &v
}

func TestParseVersionSpec(t *testing.T) {
	tests := []struct {
		raw      string
		wantMode VersionMode
		wantNum  int
		wantErr  bool
	}{
		{"", VersionProduction, 0, false},
		{"production", VersionProduction, 0, false},
		{"prod", VersionProduction, 0, false},
		{"prd", VersionProduction, 0, false},
		{"p", VersionProduction, 0, false},
		{"  PROD ", VersionProduction, 0, false},
		{"staging", VersionStaging, 0, false},
		{"stage", VersionStaging, 0, false},
		{"stag", VersionStaging, 0, false},
		{"stg", VersionStaging, 0, false},
		{"s", VersionStaging, 0, false},
		{" STAG ", VersionStaging, 0, false},
		{"latest", VersionLatest, 0, false},
		{"LATEST", VersionLatest, 0, false},
		{"1", VersionExplicit, 1, false},
		{"42", VersionExplicit, 42, false},
		{"v10", VersionExplicit, 10, false},
		{"V42", VersionExplicit, 42, false},
		{" v7 ", VersionExplicit, 7, false},
		{"active", 0, 0, true},
		{"0", 0, 0, true},
		{"-1", 0, 0, true},
		{"v", 0, 0, true},
		{"v0", 0, 0, true},
		{"v-1", 0, 0, true},
		{"v+10", 0, 0, true},
		{"vv10", 0, 0, true},
		{"invalid", 0, 0, true},
	}

	for _, tc := range tests {
		got, err := ParseVersionSpec(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseVersionSpec(%q): expected error, got %+v", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseVersionSpec(%q): unexpected error: %v", tc.raw, err)
			continue
		}
		if got.Mode != tc.wantMode || got.Explicit != tc.wantNum {
			t.Errorf("ParseVersionSpec(%q) = %+v, want {Mode:%v Explicit:%d}", tc.raw, got, tc.wantMode, tc.wantNum)
		}
	}
}

func TestResolveVersion(t *testing.T) {
	both := PropertyItem{
		ProductionVersion: intPtr(10),
		StagingVersion:    intPtr(12),
		LatestVersion:     intPtr(15),
	}
	stagingOnly := PropertyItem{
		StagingVersion: intPtr(3),
		LatestVersion:  intPtr(4),
	}
	prodOnly := PropertyItem{
		ProductionVersion: intPtr(7),
		LatestVersion:     intPtr(7),
	}
	draftOnly := PropertyItem{
		LatestVersion: intPtr(1),
	}

	tests := []struct {
		name   string
		item   PropertyItem
		spec   VersionSpec
		want   int
		wantOK bool
	}{
		{"prod present", both, VersionSpec{Mode: VersionProduction}, 10, true},
		{"stag present", both, VersionSpec{Mode: VersionStaging}, 12, true},
		{"latest present", both, VersionSpec{Mode: VersionLatest}, 15, true},
		{"explicit", draftOnly, VersionSpec{Mode: VersionExplicit, Explicit: 9}, 9, true},
		{"prod missing on staging-only", stagingOnly, VersionSpec{Mode: VersionProduction}, 0, false},
		{"stag present on staging-only", stagingOnly, VersionSpec{Mode: VersionStaging}, 3, true},
		{"stag missing on prod-only", prodOnly, VersionSpec{Mode: VersionStaging}, 0, false},
		{"prod missing on draft", draftOnly, VersionSpec{Mode: VersionProduction}, 0, false},
		{"stag missing on draft", draftOnly, VersionSpec{Mode: VersionStaging}, 0, false},
		{"latest present on draft", draftOnly, VersionSpec{Mode: VersionLatest}, 1, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ResolveVersion(tc.item, tc.spec)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("ResolveVersion() = (%d, %v), want (%d, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestMatchWildcard(t *testing.T) {
	tests := []struct {
		pattern string
		value   string
		want    bool
	}{
		{"", "", true},
		{"", "a", false},
		{"*", "", true},
		{"*", "anything.example.com", true},
		{"app.example.com", "app.example.com", true},
		{"app.example.com", "APP.EXAMPLE.COM", true},
		{"app.example.com", "api.example.com", false},
		{"*.example.com", "app.example.com", true},
		{"*.example.com", "a.b.example.com", true},
		{"*.example.com", "example.com", false},
		{"my-prop-*", "My-Prop-Prod", true},
		{"my-prop-*", "other-prop-prod", false},
		{"*shop*prod*", "my-shop-jp-prod-v2", true},
		{"*shop*prod*", "my-shop-jp-stag-v2", false},
		{"a?b", "axb", false},
		{"a?b", "a?b", true},
		{"path/to/*", "path/to/prop", true},
	}

	for _, tc := range tests {
		if got := MatchWildcard(tc.pattern, tc.value); got != tc.want {
			t.Errorf("MatchWildcard(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
}

func TestFormatAvailableVersions(t *testing.T) {
	tests := []struct {
		name string
		item PropertyItem
		want string
	}{
		{
			"all",
			PropertyItem{ProductionVersion: intPtr(10), StagingVersion: intPtr(12), LatestVersion: intPtr(15)},
			"production=v10, staging=v12, latest=v15",
		},
		{
			"staging and latest",
			PropertyItem{StagingVersion: intPtr(3), LatestVersion: intPtr(4)},
			"staging=v3, latest=v4",
		},
		{
			"prod and latest",
			PropertyItem{ProductionVersion: intPtr(7), LatestVersion: intPtr(7)},
			"production=v7, latest=v7",
		},
		{
			"latest only",
			PropertyItem{LatestVersion: intPtr(1)},
			"latest=v1",
		},
		{
			"none",
			PropertyItem{},
			"none",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatAvailableVersions(tc.item); got != tc.want {
				t.Errorf("FormatAvailableVersions() = %q, want %q", got, tc.want)
			}
		})
	}
}
