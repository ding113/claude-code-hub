// Package cchapi is a small client for the CCH management API (/api/v1) used
// to seed and inspect a stack from black-box tests. Request bodies are plain
// maps so the same driver works across CCH versions with compatible schemas.
package cchapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client talks to one CCH instance with the admin token.
type Client struct {
	BaseURL    string
	AdminToken string
	HTTP       *http.Client
}

// New returns a client with a sane timeout and no proxy (test stacks are local).
func New(baseURL, adminToken string) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &Client{
		BaseURL:    baseURL,
		AdminToken: adminToken,
		HTTP:       &http.Client{Timeout: 60 * time.Second, Transport: transport},
	}
}

// APIError is a non-2xx management API response.
type APIError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s %s: status %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// Do sends a JSON request and decodes a JSON response into out (if non-nil).
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.AdminToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &APIError{Method: method, Path: path, Status: resp.StatusCode, Body: string(data)}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: decode: %w (body %.300s)", method, path, err, data)
		}
	}
	return nil
}

// Provider is the subset of provider fields the tests read back.
type Provider struct {
	GroupPriorities map[string]int `json:"groupPriorities"`
	ID              int            `json:"id"`
	Name            string         `json:"name"`
	Weight          int            `json:"weight"`
	Priority        int            `json:"priority"`
	GroupTag        string         `json:"groupTag"`
	IsEnabled       bool           `json:"isEnabled"`
}

// CreateProvider creates a provider. spec uses the API's snake_case fields.
func (c *Client) CreateProvider(ctx context.Context, spec map[string]any) (Provider, error) {
	var p Provider
	err := c.Do(ctx, http.MethodPost, "/api/v1/providers", spec, &p)
	return p, err
}

// PatchProvider updates provider fields.
func (c *Client) PatchProvider(ctx context.Context, id int, patch map[string]any) error {
	return c.Do(ctx, http.MethodPatch, "/api/v1/providers/"+strconv.Itoa(id), patch, nil)
}

// BatchUpdateProviders applies updates to several providers (allows weight 0).
func (c *Client) BatchUpdateProviders(ctx context.Context, ids []int, updates map[string]any) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/providers:batchUpdate",
		map[string]any{"providerIds": ids, "updates": updates}, nil)
}

// DeleteProvider removes a provider.
func (c *Client) DeleteProvider(ctx context.Context, id int) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/providers/"+strconv.Itoa(id), nil, nil)
}

// ResetProviderCircuit closes a provider circuit breaker.
func (c *Client) ResetProviderCircuit(ctx context.Context, id int) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/providers/"+strconv.Itoa(id)+"/circuit:reset", map[string]any{}, nil)
}

// ProvidersHealth returns the raw provider health document, keyed by provider
// id, for the given providers (all visible providers when none are given).
func (c *Client) ProvidersHealth(ctx context.Context, ids ...int) (json.RawMessage, error) {
	path := "/api/v1/providers/health"
	if len(ids) > 0 {
		parts := make([]string, len(ids))
		for i, id := range ids {
			parts[i] = strconv.Itoa(id)
		}
		path += "?ids=" + strings.Join(parts, ",")
	}
	var raw json.RawMessage
	err := c.Do(ctx, http.MethodGet, path, nil, &raw)
	return raw, err
}

// CreateUser creates a user without a default key and returns its id.
func (c *Client) CreateUser(ctx context.Context, spec map[string]any) (int, error) {
	var out struct {
		User struct {
			ID int `json:"id"`
		} `json:"user"`
	}
	err := c.Do(ctx, http.MethodPost, "/api/v1/users?withDefaultKey=false", spec, &out)
	return out.User.ID, err
}

// PatchUser updates user fields.
func (c *Client) PatchUser(ctx context.Context, id int, patch map[string]any) error {
	return c.Do(ctx, http.MethodPatch, "/api/v1/users/"+strconv.Itoa(id), patch, nil)
}

// Key is a created API key.
type Key struct {
	ID     int    `json:"id"`
	Secret string `json:"generatedKey"`
	Name   string `json:"name"`
}

// CreateKey creates an API key for a user.
func (c *Client) CreateKey(ctx context.Context, userID int, spec map[string]any) (Key, error) {
	var k Key
	err := c.Do(ctx, http.MethodPost, "/api/v1/users/"+strconv.Itoa(userID)+"/keys", spec, &k)
	return k, err
}

// PatchKey updates key fields.
func (c *Client) PatchKey(ctx context.Context, id int, patch map[string]any) error {
	return c.Do(ctx, http.MethodPatch, "/api/v1/keys/"+strconv.Itoa(id), patch, nil)
}

// Create posts spec to a collection path such as /api/v1/sensitive-words and
// returns the created id when the response has one.
func (c *Client) Create(ctx context.Context, path string, spec map[string]any) (int, error) {
	var out map[string]any
	if err := c.Do(ctx, http.MethodPost, path, spec, &out); err != nil {
		return 0, err
	}
	return findID(out), nil
}

// Delete removes a resource by path.
func (c *Client) Delete(ctx context.Context, path string) error {
	return c.Do(ctx, http.MethodDelete, path, nil, nil)
}

func findID(v map[string]any) int {
	if id, ok := v["id"].(float64); ok {
		return int(id)
	}
	for _, nested := range v {
		if m, ok := nested.(map[string]any); ok {
			if id, ok := m["id"].(float64); ok {
				return int(id)
			}
		}
	}
	return 0
}

// UpdateSystemSettings applies a partial settings update.
func (c *Client) UpdateSystemSettings(ctx context.Context, patch map[string]any) error {
	return c.Do(ctx, http.MethodPut, "/api/v1/system/settings", patch, nil)
}

// SystemSettings returns the raw settings document.
func (c *Client) SystemSettings(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	err := c.Do(ctx, http.MethodGet, "/api/v1/system/settings", nil, &out)
	return out, err
}

// ChainItem is one provider decision in a usage log row.
type ChainItem struct {
	ID              int            `json:"id"`
	Name            string         `json:"name"`
	Reason          string         `json:"reason"`
	StatusCode      int            `json:"statusCode"`
	CircuitState    string         `json:"circuitState"`
	DecisionContext map[string]any `json:"decisionContext"`
}

// UsageLog is the subset of a usage log row the tests assert on.
type UsageLog struct {
	SpecialSettings []struct {
		Type              string `json:"type"`
		EffectivePriority bool   `json:"effectivePriority"`
	} `json:"specialSettings"`
	ID                       int         `json:"id"`
	StatusCode               *int        `json:"statusCode"`
	Model                    string      `json:"model"`
	OriginalModel            string      `json:"originalModel"`
	Endpoint                 string      `json:"endpoint"`
	SessionID                string      `json:"sessionId"`
	SourceSessionID          string      `json:"sourceSessionId"`
	RequestSequence          *int        `json:"requestSequence"`
	InputTokens              *int        `json:"inputTokens"`
	OutputTokens             *int        `json:"outputTokens"`
	CacheReadInputTokens     *int        `json:"cacheReadInputTokens"`
	CacheCreationInputTokens *int        `json:"cacheCreationInputTokens"`
	CostUSD                  *string     `json:"costUsd"`
	DurationMs               *int        `json:"durationMs"`
	TTFTMs                   *int        `json:"ttftMs"`
	ProviderChain            []ChainItem `json:"providerChain"`
	ErrorMessage             *string     `json:"errorMessage"`
	BlockedBy                *string     `json:"blockedBy"`
	KeyID                    *int        `json:"keyId"`
	UserID                   *int        `json:"userId"`
}

// SessionArtifact is the stored debug copy of one request (Redis, SESSION_TTL).
type SessionArtifact struct {
	RequestBody json.RawMessage `json:"requestBody"`
	Messages    json.RawMessage `json:"messages"`
	Response    json.RawMessage `json:"response"`
}

// SessionArtifactFor fetches the stored artifact of the request a usage row
// describes. It must be called within SESSION_TTL of the request.
func (c *Client) SessionArtifactFor(ctx context.Context, row UsageLog) (SessionArtifact, error) {
	var out SessionArtifact
	if row.RequestSequence == nil {
		return out, fmt.Errorf("usage row %d has no requestSequence", row.ID)
	}
	q := url.Values{}
	q.Set("requestSequence", strconv.Itoa(*row.RequestSequence))
	q.Set("sourceSessionId", row.SourceSessionID)
	q.Set("requestId", strconv.Itoa(row.ID))
	err := c.Do(ctx, http.MethodGet, "/api/v1/sessions/"+url.PathEscape(row.SessionID)+"?"+q.Encode(), nil, &out)
	return out, err
}

// UsageLogs lists usage log rows newest first. query keys follow the API
// (keyId, userId, providerId, model, statusCode, sessionId, startTime, limit).
func (c *Client) UsageLogs(ctx context.Context, query map[string]string) ([]UsageLog, error) {
	q := url.Values{}
	for k, v := range query {
		q.Set(k, v)
	}
	if q.Get("limit") == "" {
		q.Set("limit", "100")
	}
	var out struct {
		Items []UsageLog `json:"items"`
	}
	err := c.Do(ctx, http.MethodGet, "/api/v1/usage-logs?"+q.Encode(), nil, &out)
	return out.Items, err
}
