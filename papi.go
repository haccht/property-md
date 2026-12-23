package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/akamai/AkamaiOPEN-edgegrid-golang/v10/pkg/edgegrid"
)

const (
	defaultHTTPTimeout    = 120 * time.Second
	defaultRatePerSec     = 1.5 // 90 req/min (safely under Akamai PAPI 100 req/min sustained limit)
	defaultRateBurst      = 10  // Allows small runs to finish without artificial delay
	defaultHostnamesLimit = 100
)

// ErrRateLimited indicates that Akamai PAPI returned HTTP 429 Too Many Requests.
var ErrRateLimited = errors.New("API rate limit exceeded (HTTP 429)")

// rateLimiter is a simple, context-aware token bucket rate limiter.
type rateLimiter struct {
	mu       sync.Mutex
	rate     float64
	burst    float64
	tokens   float64
	lastTime time.Time
}

func newRateLimiter(ratePerSec float64, burst int) *rateLimiter {
	return &rateLimiter{
		rate:     ratePerSec,
		burst:    float64(burst),
		tokens:   float64(burst),
		lastTime: time.Now(),
	}
}

func (r *rateLimiter) Wait(ctx context.Context) error {
	for {
		r.mu.Lock()
		now := time.Now()
		elapsed := now.Sub(r.lastTime).Seconds()
		r.lastTime = now
		r.tokens += elapsed * r.rate
		if r.tokens > r.burst {
			r.tokens = r.burst
		}
		if r.tokens >= 1.0 {
			r.tokens -= 1.0
			r.mu.Unlock()
			return nil
		}
		waitSec := (1.0 - r.tokens) / r.rate
		r.mu.Unlock()

		timer := time.NewTimer(time.Duration(waitSec * float64(time.Second)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

type PropertyItem struct {
	PropertyID        string `json:"propertyId"`
	PropertyName      string `json:"propertyName"`
	ContractID        string `json:"contractId"`
	GroupID           string `json:"groupId"`
	LatestVersion     *int   `json:"latestVersion"`
	ProductionVersion *int   `json:"productionVersion"`
	StagingVersion    *int   `json:"stagingVersion"`
}

// HasVersionInfo reports whether this PropertyItem already carries version metadata.
func (p PropertyItem) HasVersionInfo() bool {
	return p.LatestVersion != nil || p.ProductionVersion != nil || p.StagingVersion != nil
}

type PropertyTarget struct {
	PropertyID        string
	PropertyName      string
	Version           int
	LatestVersion     *int
	ProductionVersion *int
	StagingVersion    *int
	ContractID        string
	GroupID           string
}

type accountHostnameItem struct {
	CnameFrom    string `json:"cnameFrom"`
	ContractID   string `json:"contractId"`
	GroupID      string `json:"groupId"`
	PropertyID   string `json:"propertyId"`
	PropertyName string `json:"propertyName"`
}

type accountHostnamesPage struct {
	Items            []accountHostnameItem `json:"items"`
	TotalItems       int                   `json:"totalItems"`
	CurrentItemCount int                   `json:"currentItemCount"`
	NextLink         string                `json:"nextLink"`
}

type accountHostnamesResponse struct {
	Hostnames  *accountHostnamesPage `json:"hostnames"`
	Items      []accountHostnameItem `json:"items"`
	TotalItems int                   `json:"totalItems"`
	NextLink   string                `json:"nextLink"`
}

type GroupScope struct {
	GroupID    string
	ContractID string
}

type groupsResponse struct {
	Groups struct {
		Items []struct {
			GroupID     string   `json:"groupId"`
			GroupName   string   `json:"groupName"`
			ContractIDs []string `json:"contractIds"`
		} `json:"items"`
	} `json:"groups"`
}

type propertiesResponse struct {
	Properties struct {
		Items []PropertyItem `json:"items"`
	} `json:"properties"`
}

type searchRequest struct {
	PropertyName string `json:"propertyName,omitempty"`
}

type searchResponse struct {
	Versions struct {
		Items []struct {
			PropertyID       string `json:"propertyId"`
			PropertyName     string `json:"propertyName"`
			ContractID       string `json:"contractId"`
			GroupID          string `json:"groupId"`
			PropertyVersion  int    `json:"propertyVersion"`
			ProductionStatus string `json:"productionStatus"`
			StagingStatus    string `json:"stagingStatus"`
		} `json:"items"`
	} `json:"versions"`
}

type PapiClient struct {
	baseURL    string
	accountKey string
	egConfig   *edgegrid.Config
	httpClient *http.Client
	limiter    *rateLimiter
}

func NewPapiClient(edgercPath, section, accountKey string, workers int, timeout time.Duration) (*PapiClient, error) {
	opts := []edgegrid.Option{
		edgegrid.WithSection(section),
	}
	if edgercPath != "" {
		opts = append(opts, edgegrid.WithFile(edgercPath))
	}

	cfg, err := edgegrid.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to load EdgeGrid config: %w", err)
	}

	host := strings.TrimPrefix(cfg.Host, "https://")
	host = strings.TrimPrefix(host, "http://")
	host = strings.TrimRight(host, "/")

	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = max(workers, 10)
	transport.MaxIdleConns = max(workers*2, 20)

	return &PapiClient{
		baseURL:    "https://" + host,
		accountKey: accountKey,
		egConfig:   cfg,
		httpClient: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
		limiter: newRateLimiter(defaultRatePerSec, defaultRateBurst),
	}, nil
}

func (c *PapiClient) AccessToken() string {
	return c.egConfig.AccessToken
}

func (c *PapiClient) doRequest(ctx context.Context, method, path string, query url.Values, accept string, reqBody []byte) ([]byte, error) {
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}

	u, err := url.Parse(c.baseURL + path)
	if err != nil {
		return nil, err
	}

	q := url.Values{}
	if query != nil {
		q = maps.Clone(query)
	}
	if c.accountKey != "" {
		q.Set("accountSwitchKey", c.accountKey)
	}
	u.RawQuery = q.Encode()

	var bodyReader io.Reader
	if reqBody != nil {
		bodyReader = bytes.NewReader(reqBody)
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("PAPI-Use-Prefixes", "true")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	c.egConfig.SignRequest(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, formatRateLimitError(resp.Header)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, formatHTTPError(resp.StatusCode, body)
	}

	return body, nil
}

func formatRateLimitError(h http.Header) error {
	var details []string
	for _, kv := range [][2]string{
		{"limit", "X-RateLimit-Limit"},
		{"remaining", "X-RateLimit-Remaining"},
		{"next", "X-RateLimit-Next"},
		{"retry-after", "Retry-After"},
	} {
		if v := h.Get(kv[1]); v != "" {
			details = append(details, kv[0]+"="+v)
		}
	}
	if len(details) > 0 {
		return fmt.Errorf("%w (%s)", ErrRateLimited, strings.Join(details, ", "))
	}
	return ErrRateLimited
}

// ResolveGroupScopes resolves a -g value into one or more GroupScopes.
// When requireContracts is false and groupFilter starts with "grp_", it is returned as-is without calling /papi/v1/groups.
// Otherwise, GET /papi/v1/groups is queried to match exact groupId (for "grp_" values) or exact groupName and include contractIds.
func (c *PapiClient) ResolveGroupScopes(ctx context.Context, groupFilter string, requireContracts bool) ([]GroupScope, error) {
	if !requireContracts && strings.HasPrefix(groupFilter, "grp_") {
		return []GroupScope{{GroupID: groupFilter}}, nil
	}

	body, err := c.doRequest(ctx, http.MethodGet, "/papi/v1/groups", nil, "application/json", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch groups: %w", err)
	}

	var resp groupsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse groups JSON: %w", err)
	}

	matchByID := strings.HasPrefix(groupFilter, "grp_")
	matchedGroup := false
	seen := make(map[GroupScope]bool)
	var scopes []GroupScope
	for _, g := range resp.Groups.Items {
		if g.GroupID == "" {
			continue
		}
		if matchByID {
			if g.GroupID != groupFilter {
				continue
			}
		} else if g.GroupName != groupFilter {
			continue
		}
		matchedGroup = true
		if len(g.ContractIDs) == 0 {
			if !requireContracts {
				sc := GroupScope{GroupID: g.GroupID}
				if !seen[sc] {
					seen[sc] = true
					scopes = append(scopes, sc)
				}
			}
			continue
		}
		for _, cid := range g.ContractIDs {
			if cid == "" {
				continue
			}
			sc := GroupScope{GroupID: g.GroupID, ContractID: cid}
			if !seen[sc] {
				seen[sc] = true
				scopes = append(scopes, sc)
			}
		}
	}
	if len(scopes) == 0 {
		if matchedGroup {
			return nil, fmt.Errorf("group %q has no associated contracts", groupFilter)
		}
		return nil, fmt.Errorf("group %q not found", groupFilter)
	}
	return scopes, nil
}

// FetchAllGroupScopes queries GET /papi/v1/groups and returns all unique (groupId, contractId) scopes in the account.
func (c *PapiClient) FetchAllGroupScopes(ctx context.Context) ([]GroupScope, error) {
	body, err := c.doRequest(ctx, http.MethodGet, "/papi/v1/groups", nil, "application/json", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch groups: %w", err)
	}

	var resp groupsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse groups JSON: %w", err)
	}

	seen := make(map[GroupScope]bool)
	var scopes []GroupScope
	for _, g := range resp.Groups.Items {
		if g.GroupID == "" {
			continue
		}
		for _, cid := range g.ContractIDs {
			if cid == "" {
				continue
			}
			sc := GroupScope{GroupID: g.GroupID, ContractID: cid}
			if !seen[sc] {
				seen[sc] = true
				scopes = append(scopes, sc)
			}
		}
	}
	slices.SortFunc(scopes, func(a, b GroupScope) int {
		if c := cmp.Compare(a.GroupID, b.GroupID); c != 0 {
			return c
		}
		return cmp.Compare(a.ContractID, b.ContractID)
	})
	return scopes, nil
}

// ListAccountHostnames queries GET /papi/v1/hostnames with pagination and returns deduplicated PropertyItem stubs.
// hostnamePattern supports server-side '*' wildcards (empty matches all active hostnames).
// network should be "production", "staging", or "" (both networks).
// scope is optional; when GroupID/ContractID are non-empty, results are filtered server-side.
func (c *PapiClient) ListAccountHostnames(ctx context.Context, hostnamePattern, network string, scope GroupScope) ([]PropertyItem, error) {
	byID := make(map[string]PropertyItem)
	order := make([]string, 0)
	offset := 0

	for {
		q := url.Values{}
		q.Set("limit", strconv.Itoa(defaultHostnamesLimit))
		q.Set("offset", strconv.Itoa(offset))
		if hostnamePattern != "" {
			q.Set("hostname", hostnamePattern)
		}
		if network != "" {
			q.Set("network", strings.ToUpper(network))
		}
		if scope.GroupID != "" {
			q.Set("groupId", scope.GroupID)
		}
		if scope.ContractID != "" {
			q.Set("contractId", scope.ContractID)
		}

		body, err := c.doRequest(ctx, http.MethodGet, "/papi/v1/hostnames", q, "application/json", nil)
		if err != nil {
			return nil, err
		}

		var resp accountHostnamesResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("failed to parse hostnames JSON: %w", err)
		}

		var pageItems []accountHostnameItem
		var totalItems int
		var nextLink string
		if resp.Hostnames != nil {
			pageItems = resp.Hostnames.Items
			totalItems = resp.Hostnames.TotalItems
			nextLink = resp.Hostnames.NextLink
		} else {
			pageItems = resp.Items
			totalItems = resp.TotalItems
			nextLink = resp.NextLink
		}

		for _, h := range pageItems {
			if h.PropertyID == "" {
				continue
			}
			if _, exists := byID[h.PropertyID]; !exists {
				name := h.PropertyName
				if name == "" {
					name = h.CnameFrom
				}
				byID[h.PropertyID] = PropertyItem{
					PropertyID:   h.PropertyID,
					PropertyName: name,
					ContractID:   h.ContractID,
					GroupID:      h.GroupID,
				}
				order = append(order, h.PropertyID)
			}
		}

		if len(pageItems) == 0 {
			break
		}
		offset += len(pageItems)
		if totalItems > 0 && offset >= totalItems {
			break
		}
		if totalItems == 0 && nextLink == "" && len(pageItems) < defaultHostnamesLimit {
			break
		}
	}

	items := make([]PropertyItem, 0, len(order))
	for _, id := range order {
		items = append(items, byID[id])
	}
	return items, nil
}

// SearchPropertyByName calls POST /papi/v1/search/find-by-value for an exact propertyName lookup.
func (c *PapiClient) SearchPropertyByName(ctx context.Context, propertyName string) ([]PropertyItem, error) {
	payload, err := json.Marshal(searchRequest{PropertyName: propertyName})
	if err != nil {
		return nil, err
	}

	body, err := c.doRequest(ctx, http.MethodPost, "/papi/v1/search/find-by-value", nil, "application/json", payload)
	if err != nil {
		return nil, err
	}

	var resp searchResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse search JSON: %w", err)
	}

	byID := make(map[string]*PropertyItem)
	order := make([]string, 0)

	for _, v := range resp.Versions.Items {
		if v.PropertyID == "" {
			continue
		}
		item, exists := byID[v.PropertyID]
		if !exists {
			item = &PropertyItem{
				PropertyID:   v.PropertyID,
				PropertyName: v.PropertyName,
				ContractID:   v.ContractID,
				GroupID:      v.GroupID,
			}
			byID[v.PropertyID] = item
			order = append(order, v.PropertyID)
		}
		ver := v.PropertyVersion
		if item.LatestVersion == nil || ver > *item.LatestVersion {
			item.LatestVersion = &ver
		}
		if strings.EqualFold(v.ProductionStatus, "ACTIVE") {
			item.ProductionVersion = &ver
		}
		if strings.EqualFold(v.StagingStatus, "ACTIVE") {
			item.StagingVersion = &ver
		}
	}

	items := make([]PropertyItem, 0, len(order))
	for _, id := range order {
		items = append(items, *byID[id])
	}
	return items, nil
}

// FetchGroupProperties retrieves all properties (including version metadata) for a group/contract scope.
func (c *PapiClient) FetchGroupProperties(ctx context.Context, scope GroupScope) ([]PropertyItem, error) {
	q := url.Values{}
	if scope.ContractID != "" {
		q.Set("contractId", scope.ContractID)
	}
	if scope.GroupID != "" {
		q.Set("groupId", scope.GroupID)
	}

	body, err := c.doRequest(ctx, http.MethodGet, "/papi/v1/properties", q, "application/json", nil)
	if err != nil {
		return nil, err
	}

	var resp propertiesResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse properties JSON: %w", err)
	}
	return resp.Properties.Items, nil
}

func (c *PapiClient) FetchPropertyXML(ctx context.Context, target PropertyTarget) ([]byte, error) {
	path := fmt.Sprintf("/papi/v1/properties/%s/versions/%d", target.PropertyID, target.Version)
	q := url.Values{}
	q.Set("contractId", target.ContractID)
	q.Set("groupId", target.GroupID)

	body, err := c.doRequest(ctx, http.MethodGet, path, q, "text/xml", nil)
	if err != nil {
		return nil, err
	}

	if !IsXMLResponse(body) {
		return nil, fmt.Errorf("non-XML response received: %s", firstLines(string(body), 3))
	}
	return body, nil
}

func (c *PapiClient) FetchPropertyRulesJSON(ctx context.Context, target PropertyTarget) ([]byte, error) {
	path := fmt.Sprintf("/papi/v1/properties/%s/versions/%d/rules", target.PropertyID, target.Version)
	q := url.Values{}
	q.Set("contractId", target.ContractID)
	q.Set("groupId", target.GroupID)

	body, err := c.doRequest(ctx, http.MethodGet, path, q, "application/json", nil)
	if err != nil {
		return nil, err
	}

	if !json.Valid(body) {
		return nil, fmt.Errorf("non-JSON response received: %s", firstLines(string(body), 3))
	}
	return body, nil
}

func formatHTTPError(statusCode int, body []byte) error {
	var problem struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(body, &problem); err == nil && (problem.Title != "" || problem.Detail != "") {
		if problem.Title != "" && problem.Detail != "" {
			return fmt.Errorf("HTTP %d (%s): %s", statusCode, problem.Title, problem.Detail)
		}
		if problem.Detail != "" {
			return fmt.Errorf("HTTP %d: %s", statusCode, problem.Detail)
		}
		return fmt.Errorf("HTTP %d: %s", statusCode, problem.Title)
	}
	return fmt.Errorf("HTTP %d: %s", statusCode, firstLines(string(body), 5))
}

func firstLines(s string, maxLines int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	return strings.Join(lines, "\n")
}
