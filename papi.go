package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/akamai/AkamaiOPEN-edgegrid-golang/v10/pkg/edgegrid"
)

const defaultHTTPTimeout = 30 * time.Second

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

type PapiClient struct {
	baseURL    string
	accountKey string
	egConfig   *edgegrid.Config
	httpClient *http.Client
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
	}, nil
}

func (c *PapiClient) AccessToken() string {
	return c.egConfig.AccessToken
}

func (c *PapiClient) doGet(ctx context.Context, path string, query url.Values, accept string) ([]byte, int, error) {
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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("PAPI-Use-Prefixes", "true")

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

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		preview := firstLines(string(body), 3)
		return body, resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, preview)
	}

	return body, resp.StatusCode, nil
}

func (c *PapiClient) FetchGroupContractPairs(ctx context.Context) ([]GroupContractPair, error) {
	body, _, err := c.doGet(ctx, "/papi/v1/groups", nil, "application/json")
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

	body, _, err := c.doGet(ctx, "/papi/v1/properties", q, "application/json")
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

	body, _, err := c.doGet(ctx, path, q, "text/xml")
	if err != nil {
		return nil, err
	}

	if !IsXMLResponse(body) {
		return nil, fmt.Errorf("non-XML response received: %s", firstLines(string(body), 3))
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
