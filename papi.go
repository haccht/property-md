package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/akamai/AkamaiOPEN-edgegrid-golang/v10/pkg/edgegrid"
)

const (
	defaultHTTPTimeout    = 30 * time.Second
	defaultRatePerSec     = 1.5 // 90 req/min (safely under Akamai PAPI 100 req/min sustained limit)
	defaultRateBurst      = 10  // Allows small runs to finish without artificial delay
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

type GroupContractPair struct {
	GroupID    string
	GroupName  string
	ContractID string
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

type PropertyTarget struct {
	PropertyID   string
	PropertyName string
	Version      int
	ContractID   string
	GroupID      string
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
	Hostname     string `json:"hostname,omitempty"`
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

func NewPapiClient(edgercPath, section, accountKey string) (*PapiClient, error) {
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

	return &PapiClient{
		baseURL:    "https://" + host,
		accountKey: accountKey,
		egConfig:   cfg,
		httpClient: &http.Client{Timeout: defaultHTTPTimeout},
		limiter:    newRateLimiter(defaultRatePerSec, defaultRateBurst),
	}, nil
}

func (c *PapiClient) AccessToken() string {
	return c.egConfig.AccessToken
}

func (c *PapiClient) doRequest(ctx context.Context, method, path string, query url.Values, accept string, reqBody []byte) ([]byte, int, error) {
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, 0, err
	}

	u, err := url.Parse(c.baseURL + path)
	if err != nil {
		return nil, 0, err
	}

	q := url.Values{}
	for k, vals := range query {
		for _, v := range vals {
			q.Add(k, v)
		}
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
		return nil, 0, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("PAPI-Use-Prefixes", "true")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	c.egConfig.SignRequest(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		var details []string
		if v := resp.Header.Get("X-RateLimit-Limit"); v != "" {
			details = append(details, "limit="+v)
		}
		if v := resp.Header.Get("X-RateLimit-Remaining"); v != "" {
			details = append(details, "remaining="+v)
		}
		if v := resp.Header.Get("X-RateLimit-Next"); v != "" {
			details = append(details, "next="+v)
		}
		if v := resp.Header.Get("Retry-After"); v != "" {
			details = append(details, "retry-after="+v)
		}
		if len(details) > 0 {
			return body, resp.StatusCode, fmt.Errorf("%w (%s)", ErrRateLimited, strings.Join(details, ", "))
		}
		return body, resp.StatusCode, ErrRateLimited
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		preview := firstLines(string(body), 3)
		return body, resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, preview)
	}

	return body, resp.StatusCode, nil
}

func (c *PapiClient) searchFindByValue(ctx context.Context, reqPayload searchRequest) ([]PropertyItem, error) {
	payload, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, err
	}

	body, _, err := c.doRequest(ctx, http.MethodPost, "/papi/v1/search/find-by-value", nil, "application/json", payload)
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
			vCopy := ver
			item.LatestVersion = &vCopy
		}
		if strings.EqualFold(v.ProductionStatus, "ACTIVE") {
			vCopy := ver
			item.ProductionVersion = &vCopy
		}
		if strings.EqualFold(v.StagingStatus, "ACTIVE") {
			vCopy := ver
			item.StagingVersion = &vCopy
		}
	}

	items := make([]PropertyItem, 0, len(order))
	for _, id := range order {
		items = append(items, *byID[id])
	}
	return items, nil
}

// SearchPropertyByName searches by propertyName first, and falls back to hostname if no match is found.
func (c *PapiClient) SearchPropertyByName(ctx context.Context, value string) ([]PropertyItem, error) {
	items, err := c.searchFindByValue(ctx, searchRequest{PropertyName: value})
	if err != nil || len(items) > 0 {
		return items, err
	}

	stdLog.Info("No propertyName match for %q; retrying find-by-value with hostname...", value)
	return c.searchFindByValue(ctx, searchRequest{Hostname: value})
}

func (c *PapiClient) FetchGroupContractPairs(ctx context.Context) ([]GroupContractPair, error) {
	body, _, err := c.doRequest(ctx, http.MethodGet, "/papi/v1/groups", nil, "application/json", nil)
	if err != nil {
		return nil, err
	}

	var resp groupsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse groups JSON: %w", err)
	}

	var pairs []GroupContractPair
	for _, g := range resp.Groups.Items {
		if g.GroupID == "" {
			continue
		}
		for _, cid := range g.ContractIDs {
			if cid == "" {
				continue
			}
			pairs = append(pairs, GroupContractPair{
				GroupID:    g.GroupID,
				GroupName:  g.GroupName,
				ContractID: cid,
			})
		}
	}
	return pairs, nil
}

func (c *PapiClient) FetchProperties(ctx context.Context, groupID, contractID string) ([]PropertyItem, error) {
	q := url.Values{}
	q.Set("contractId", contractID)
	q.Set("groupId", groupID)

	body, _, err := c.doRequest(ctx, http.MethodGet, "/papi/v1/properties", q, "application/json", nil)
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

	body, _, err := c.doRequest(ctx, http.MethodGet, path, q, "text/xml", nil)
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

	body, _, err := c.doRequest(ctx, http.MethodGet, path, q, "application/json", nil)
	if err != nil {
		return nil, err
	}

	if !json.Valid(body) {
		return nil, fmt.Errorf("non-JSON response received: %s", firstLines(string(body), 3))
	}
	return body, nil
}

func firstLines(s string, maxLines int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	return strings.Join(lines, "\n")
}
