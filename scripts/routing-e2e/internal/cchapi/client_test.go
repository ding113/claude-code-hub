package cchapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

type call struct {
	method, path, body string
}

func fakeAPI(t *testing.T) (*Client, func() []call) {
	t.Helper()
	var mu sync.Mutex
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer admin" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errorCode":"auth.invalid"}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, call{r.Method, r.URL.RequestURI(), string(b)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/providers":
			_, _ = w.Write([]byte(`{"id":7,"name":"p","weight":1,"priority":0,"groupTag":"g","isEnabled":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/users":
			_, _ = w.Write([]byte(`{"user":{"id":3}}`))
		case strings.HasSuffix(r.URL.Path, "/keys") && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":9,"generatedKey":"sk-x","name":"k"}`))
		case r.URL.Path == "/api/v1/sensitive-words":
			_, _ = w.Write([]byte(`{"item":{"id":11}}`))
		case r.URL.Path == "/api/v1/usage-logs":
			_, _ = w.Write([]byte(`{"items":[{"id":1,"statusCode":200,"providerChain":[{"id":7}]}]}`))
		case r.URL.Path == "/api/v1/system/settings" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"enableMemoryAdmission":false}`))
		case r.URL.Path == "/api/v1/providers/health":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.URL.Path == "/api/v1/bad-json":
			_, _ = w.Write([]byte(`not json`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, "admin"), func() []call {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func TestClientCalls(t *testing.T) {
	c, recorded := fakeAPI(t)
	ctx := context.Background()
	p, err := c.CreateProvider(ctx, map[string]any{"name": "p"})
	if err != nil || p.ID != 7 || p.GroupTag != "g" {
		t.Fatalf("provider %+v %v", p, err)
	}
	uid, err := c.CreateUser(ctx, map[string]any{"name": "u"})
	if err != nil || uid != 3 {
		t.Fatalf("user %d %v", uid, err)
	}
	k, err := c.CreateKey(ctx, uid, map[string]any{"name": "k"})
	if err != nil || k.Secret != "sk-x" || k.ID != 9 {
		t.Fatalf("key %+v %v", k, err)
	}
	id, err := c.Create(ctx, "/api/v1/sensitive-words", map[string]any{"word": "w"})
	if err != nil || id != 11 {
		t.Fatalf("create %d %v", id, err)
	}
	rows, err := c.UsageLogs(ctx, map[string]string{"keyId": "9"})
	if err != nil || len(rows) != 1 || *rows[0].StatusCode != 200 || rows[0].ProviderChain[0].ID != 7 {
		t.Fatalf("usage %+v %v", rows, err)
	}
	settings, err := c.SystemSettings(ctx)
	if err != nil || settings["enableMemoryAdmission"] != false {
		t.Fatalf("settings %v %v", settings, err)
	}
	if _, err := c.ProvidersHealth(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ProvidersHealth(ctx, 7, 8); err != nil {
		t.Fatal(err)
	}
	for _, f := range []func() error{
		func() error { return c.PatchProvider(ctx, 7, map[string]any{"weight": 2}) },
		func() error { return c.BatchUpdateProviders(ctx, []int{7}, map[string]any{"weight": 0}) },
		func() error { return c.DeleteProvider(ctx, 7) },
		func() error { return c.ResetProviderCircuit(ctx, 7) },
		func() error { return c.PatchUser(ctx, 3, map[string]any{"isEnabled": false}) },
		func() error { return c.PatchKey(ctx, 9, map[string]any{"isEnabled": false}) },
		func() error { return c.Delete(ctx, "/api/v1/sensitive-words/11") },
		func() error { return c.UpdateSystemSettings(ctx, map[string]any{"a": 1}) },
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	calls := recorded()
	var batch map[string]any
	for _, cl := range calls {
		if cl.path == "/api/v1/providers:batchUpdate" {
			_ = json.Unmarshal([]byte(cl.body), &batch)
		}
	}
	if batch["updates"].(map[string]any)["weight"].(float64) != 0 {
		t.Errorf("batch body %v", batch)
	}
	if !strings.Contains(calls[4].path, "keyId=9") || !strings.Contains(calls[4].path, "limit=100") {
		t.Errorf("usage query %s", calls[4].path)
	}
}

func TestClientErrors(t *testing.T) {
	c, _ := fakeAPI(t)
	ctx := context.Background()
	if err := c.Do(ctx, http.MethodGet, "/api/v1/bad-json", nil, &map[string]any{}); err == nil {
		t.Fatal("expected decode error")
	}
	bad := New(c.BaseURL, "nope")
	err := bad.Do(ctx, http.MethodGet, "/api/v1/x", nil, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 401 || !strings.Contains(apiErr.Error(), "auth.invalid") {
		t.Fatalf("api error %v", err)
	}
	if err := New("http://127.0.0.1:1", "a").Do(ctx, http.MethodGet, "/", nil, nil); err == nil {
		t.Fatal("expected transport error")
	}
	if err := c.Do(ctx, http.MethodPost, "/x", map[string]any{"f": func() {}}, nil); err == nil {
		t.Fatal("expected marshal error")
	}
	if findID(map[string]any{"x": 1}) != 0 {
		t.Fatal("findID without id")
	}
}
