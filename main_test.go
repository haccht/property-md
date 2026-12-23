package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/akamai/AkamaiOPEN-edgegrid-golang/v10/pkg/edgegrid"
)

func TestParseCLI_VersionAndRemovedNetworkFlag(t *testing.T) {
	cfg, help, err := parseCLI([]string{"app.example.com"})
	if err != nil || help {
		t.Fatalf("parseCLI default failed: err=%v help=%v", err, help)
	}
	if cfg.version.Mode != VersionProduction {
		t.Errorf("default version mode = %v, want VersionProduction", cfg.version.Mode)
	}
	if cfg.propertySearch {
		t.Errorf("default propertySearch = true, want false")
	}

	cfg, _, err = parseCLI([]string{"-p", "my-prop"})
	if err != nil {
		t.Fatalf("parseCLI -p failed: %v", err)
	}
	if !cfg.propertySearch {
		t.Errorf("-p propertySearch = false, want true")
	}

	cfg, _, err = parseCLI([]string{"--property", "my-prop"})
	if err != nil {
		t.Fatalf("parseCLI --property failed: %v", err)
	}
	if !cfg.propertySearch {
		t.Errorf("--property propertySearch = false, want true")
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

func newTestPapiClient(srv *httptest.Server) *PapiClient {
	host := strings.TrimPrefix(srv.URL, "http://")
	return &PapiClient{
		baseURL: srv.URL,
		egConfig: &edgegrid.Config{
			Host:         host,
			ClientToken:  "test-client-token",
			ClientSecret: "test-client-secret",
			AccessToken:  "test-access-token",
			MaxBody:      131072,
		},
		httpClient: srv.Client(),
		limiter:    newRateLimiter(10000, 10000),
	}
}

func captureStdLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	stdLog.mu.Lock()
	origW := stdLog.w
	origVerbose := stdLog.verbose
	stdLog.w = &buf
	stdLog.verbose = false
	stdLog.mu.Unlock()
	t.Cleanup(func() {
		stdLog.mu.Lock()
		stdLog.w = origW
		stdLog.verbose = origVerbose
		stdLog.mu.Unlock()
	})
	return &buf
}

func TestDiscoverProperties_HostnameMode_NoFallback(t *testing.T) {
	var findByValueCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/papi/v1/hostnames":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"hostnames":{"items":[],"totalItems":0}}`))
		case "/papi/v1/search/find-by-value":
			findByValueCalls.Add(1)
			http.Error(w, "should not be called in hostname mode", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	logs := captureStdLog(t)
	client := newTestPapiClient(srv)
	cfg := config{
		propertySearch: false,
		version:        VersionSpec{Mode: VersionProduction},
		workers:        2,
		patterns:       []string{"inactive-prop"},
	}

	targets, err := discoverProperties(context.Background(), client, cfg, false)
	if err != nil {
		t.Fatalf("discoverProperties failed: %v", err)
	}
	if len(targets) != 0 {
		t.Errorf("got %d targets, want 0", len(targets))
	}
	if findByValueCalls.Load() != 0 {
		t.Errorf("find-by-value was called %d times in hostname mode, want 0", findByValueCalls.Load())
	}
	if !strings.Contains(logs.String(), "-p/--property") {
		t.Errorf("expected warning hint mentioning -p/--property, got logs:\n%s", logs.String())
	}
}

func TestDiscoverProperties_PropertyMode_ExactAndAvailableVersionWarning(t *testing.T) {
	var hostnamesCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/papi/v1/hostnames":
			hostnamesCalls.Add(1)
			http.Error(w, "should not be called in property mode", http.StatusInternalServerError)
		case "/papi/v1/search/find-by-value":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"versions": {
					"items": [
						{"propertyId":"prp_1","propertyName":"staging-only-prop","contractId":"ctr_1","groupId":"grp_1","propertyVersion":3,"productionStatus":"INACTIVE","stagingStatus":"ACTIVE"},
						{"propertyId":"prp_1","propertyName":"staging-only-prop","contractId":"ctr_1","groupId":"grp_1","propertyVersion":4,"productionStatus":"INACTIVE","stagingStatus":"INACTIVE"}
					]
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newTestPapiClient(srv)

	// List mode returns staging-only property with PROD=nil, STAG=3, LATEST=4.
	listCfg := config{
		propertySearch: true,
		listOnly:       true,
		version:        VersionSpec{Mode: VersionProduction},
		workers:        2,
		patterns:       []string{"staging-only-prop"},
	}
	targets, err := discoverProperties(context.Background(), client, listCfg, false)
	if err != nil {
		t.Fatalf("discoverProperties list failed: %v", err)
	}
	if len(targets) != 1 {
		t.Fatalf("got %d targets, want 1", len(targets))
	}
	if targets[0].ProductionVersion != nil || targets[0].StagingVersion == nil || *targets[0].StagingVersion != 3 || targets[0].LatestVersion == nil || *targets[0].LatestVersion != 4 {
		t.Errorf("unexpected versions: %+v", targets[0])
	}
	if hostnamesCalls.Load() != 0 {
		t.Errorf("hostnames endpoint called %d times in property mode, want 0", hostnamesCalls.Load())
	}

	// Download mode with -V production warns with available versions.
	logs := captureStdLog(t)
	dlCfg := config{
		propertySearch: true,
		listOnly:       false,
		version:        VersionSpec{Mode: VersionProduction},
		workers:        2,
		patterns:       []string{"staging-only-prop"},
	}
	targets, err = discoverProperties(context.Background(), client, dlCfg, false)
	if err != nil {
		t.Fatalf("discoverProperties download failed: %v", err)
	}
	if len(targets) != 0 {
		t.Errorf("got %d targets, want 0", len(targets))
	}
	if !strings.Contains(logs.String(), "(available: staging=v3, latest=v4)") {
		t.Errorf("expected available version details in warning, got:\n%s", logs.String())
	}
}

func TestDiscoverProperties_PropertyMode_WildcardWithGroup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/papi/v1/groups":
			_, _ = w.Write([]byte(`{
				"groups": {
					"items": [
						{"groupId":"grp_100","groupName":"Target Group","contractIds":["ctr_1"]},
						{"groupId":"grp_200","groupName":"Other Group","contractIds":["ctr_2"]}
					]
				}
			}`))
		case "/papi/v1/properties":
			if r.URL.Query().Get("groupId") != "grp_100" || r.URL.Query().Get("contractId") != "ctr_1" {
				http.Error(w, "unexpected group/contract query: "+r.URL.RawQuery, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{
				"properties": {
					"items": [
						{"propertyId":"prp_1","propertyName":"my-prop-active","contractId":"ctr_1","groupId":"grp_100","productionVersion":5,"stagingVersion":5,"latestVersion":5},
						{"propertyId":"prp_2","propertyName":"my-prop-draft","contractId":"ctr_1","groupId":"grp_100","productionVersion":null,"stagingVersion":null,"latestVersion":1},
						{"propertyId":"prp_3","propertyName":"other-prop","contractId":"ctr_1","groupId":"grp_100","productionVersion":2,"stagingVersion":2,"latestVersion":2}
					]
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newTestPapiClient(srv)
	cfg := config{
		propertySearch: true,
		groupFilter:    "grp_100",
		listOnly:       true,
		version:        VersionSpec{Mode: VersionProduction},
		workers:        2,
		patterns:       []string{"my-prop-*"},
	}

	targets, err := discoverProperties(context.Background(), client, cfg, false)
	if err != nil {
		t.Fatalf("discoverProperties wildcard with group failed: %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("got %d targets, want 2: %+v", len(targets), targets)
	}
	if targets[0].PropertyName != "my-prop-active" || targets[1].PropertyName != "my-prop-draft" {
		t.Errorf("unexpected matched properties: %+v", targets)
	}
	if targets[1].ProductionVersion != nil || targets[1].StagingVersion != nil || *targets[1].LatestVersion != 1 {
		t.Errorf("expected inactive draft versions, got: %+v", targets[1])
	}
}

func TestDiscoverProperties_PropertyMode_AllGroupsWarning(t *testing.T) {
	var groupsJSON strings.Builder
	groupsJSON.WriteString(`{"groups":{"items":[`)
	for i := 1; i <= 12; i++ {
		if i > 1 {
			groupsJSON.WriteByte(',')
		}
		fmt.Fprintf(&groupsJSON, `{"groupId":"grp_%02d","groupName":"Group %d","contractIds":["ctr_1"]}`, i, i)
	}
	groupsJSON.WriteString(`]}}`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/papi/v1/groups":
			_, _ = w.Write([]byte(groupsJSON.String()))
		case "/papi/v1/properties":
			gid := r.URL.Query().Get("groupId")
			if gid == "grp_01" {
				_, _ = w.Write([]byte(`{"properties":{"items":[{"propertyId":"prp_1","propertyName":"alpha-draft","contractId":"ctr_1","groupId":"grp_01","latestVersion":1}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"properties":{"items":[]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	logs := captureStdLog(t)
	client := newTestPapiClient(srv)
	cfg := config{
		propertySearch: true,
		listOnly:       true,
		version:        VersionSpec{Mode: VersionProduction},
		workers:        4,
	}

	targets, err := discoverProperties(context.Background(), client, cfg, false)
	if err != nil {
		t.Fatalf("discoverProperties all-groups scan failed: %v", err)
	}
	if len(targets) != 1 || targets[0].PropertyName != "alpha-draft" {
		t.Fatalf("unexpected targets: %+v", targets)
	}
	logOut := logs.String()
	if !strings.Contains(logOut, "Scanning 12 group/contract scopes across the account") || !strings.Contains(logOut, "-g/--group") {
		t.Errorf("expected large group-scan warning, got logs:\n%s", logOut)
	}
}
