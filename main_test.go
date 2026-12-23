package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestParseCLI_VersionAndRemovedNetworkFlag(t *testing.T) {
	cfg, help, err := parseCLI([]string{"app.example.com"})
	if err != nil || help {
		t.Fatalf("parseCLI default failed: err=%v help=%v", err, help)
	}
	if cfg.version.Mode != VersionProduction {
		t.Errorf("default version mode = %v, want VersionProduction", cfg.version.Mode)
	}

	for _, flagVal := range []string{"staging", "stag", "stg", "stage", "s"} {
		cfg, _, err := parseCLI([]string{"-V", flagVal})
		if err != nil {
			t.Fatalf("parseCLI -V %s failed: %v", flagVal, err)
		}
		if cfg.version.Mode != VersionStaging {
			t.Errorf("-V %s mode = %v, want VersionStaging", flagVal, cfg.version.Mode)
		}
	}

	for _, flagVal := range []string{"production", "prod", "prd", "p"} {
		cfg, _, err := parseCLI([]string{"-V", flagVal})
		if err != nil {
			t.Fatalf("parseCLI -V %s failed: %v", flagVal, err)
		}
		if cfg.version.Mode != VersionProduction {
			t.Errorf("-V %s mode = %v, want VersionProduction", flagVal, cfg.version.Mode)
		}
	}

	if _, _, err := parseCLI([]string{"-n", "staging"}); err == nil {
		t.Errorf("expected error for removed -n flag, got nil")
	}
	if _, _, err := parseCLI([]string{"--network", "staging"}); err == nil {
		t.Errorf("expected error for removed --network flag, got nil")
	}
	if _, _, err := parseCLI([]string{"-V", "active"}); err == nil {
		t.Errorf("expected error for removed -V active, got nil")
	}
}

func TestWriteTargetList_Text(t *testing.T) {
	targets := []PropertyTarget{
		{
			PropertyName:      "api.example.com",
			PropertyID:        "prp_2",
			ProductionVersion: nil,
			StagingVersion:    intPtr(3),
			LatestVersion:     intPtr(4),
		},
		{
			PropertyName:      "app.example.com",
			PropertyID:        "prp_1",
			ProductionVersion: intPtr(42),
			StagingVersion:    intPtr(42),
			LatestVersion:     intPtr(42),
		},
		{
			PropertyName:      "draft.example.com",
			PropertyID:        "prp_3",
			ProductionVersion: nil,
			StagingVersion:    nil,
			LatestVersion:     intPtr(1),
		},
		{
			PropertyName:      "prod-only.example.com",
			PropertyID:        "prp_4",
			ProductionVersion: intPtr(10),
			StagingVersion:    nil,
			LatestVersion:     intPtr(10),
		},
	}

	var buf bytes.Buffer
	if err := writeTargetList(&buf, false, targets); err != nil {
		t.Fatalf("writeTargetList text failed: %v", err)
	}

	want := strings.Join([]string{
		"PROPERTY               PROD  STAG  LATEST",
		"api.example.com        -     v3    v4",
		"app.example.com        v42   v42   v42",
		"draft.example.com      -     -     v1",
		"prod-only.example.com  v10   -     v10",
		"",
	}, "\n")

	if got := buf.String(); got != want {
		t.Errorf("text list mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriteTargetList_JSON(t *testing.T) {
	targets := []PropertyTarget{
		{
			PropertyName:      "api.example.com",
			PropertyID:        "prp_2",
			ProductionVersion: nil,
			StagingVersion:    intPtr(3),
			LatestVersion:     intPtr(4),
			GroupID:           "grp_100",
			ContractID:        "ctr_1-ABC",
		},
		{
			PropertyName:      "app.example.com",
			PropertyID:        "prp_1",
			ProductionVersion: intPtr(42),
			StagingVersion:    intPtr(42),
			LatestVersion:     intPtr(42),
			GroupID:           "grp_100",
			ContractID:        "ctr_1-ABC",
		},
	}

	var buf bytes.Buffer
	if err := writeTargetList(&buf, true, targets); err != nil {
		t.Fatalf("writeTargetList JSON failed: %v", err)
	}

	var raw []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &raw); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, buf.String())
	}
	if len(raw) != 2 {
		t.Fatalf("len = %d, want 2", len(raw))
	}
	if v, exists := raw[0]["productionVersion"]; !exists || v != nil {
		t.Errorf("expected productionVersion=null for api.example.com, got exists=%v val=%v", exists, v)
	}
	if raw[0]["stagingVersion"] != float64(3) || raw[0]["latestVersion"] != float64(4) {
		t.Errorf("unexpected versions for api.example.com: %+v", raw[0])
	}
	if raw[1]["productionVersion"] != float64(42) {
		t.Errorf("unexpected productionVersion for app.example.com: %+v", raw[1])
	}
}
