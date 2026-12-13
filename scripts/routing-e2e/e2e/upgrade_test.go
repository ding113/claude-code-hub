package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/cchapi"
	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
)

// Upgrade continuity runs in phases against one stack whose app image is
// swapped in between (run.sh upgrade):
//
//	pre       on the old image: seed, establish sticky session, spend part of a quota
//	post      on the new image: everything seeded before still works and continues
//	rollback  on the old image again: the data written by the new image is readable
//
// The phase comes from CCH_E2E_UPGRADE_PHASE; the tests skip when it is unset.

type upgradeState struct {
	Group        string            `json:"group"`
	Tags         map[string]string `json:"tags"`
	ProviderIDs  map[string]int    `json:"providerIds"`
	UserID       int               `json:"userId"`
	KeyID        int               `json:"keyId"`
	Key          string            `json:"key"`
	QuotaKeyID   int               `json:"quotaKeyId"`
	QuotaKey     string            `json:"quotaKey"`
	Session      string            `json:"session"`
	StickyTag    string            `json:"stickyTag"`
	History      []any             `json:"history"`
	UsageRows    int               `json:"usageRows"`
	FilterMarker string            `json:"filterMarker"`
}

func upgradePhase(t *testing.T) string {
	phase := os.Getenv("CCH_E2E_UPGRADE_PHASE")
	if phase == "" {
		t.Skip("CCH_E2E_UPGRADE_PHASE not set")
	}
	return phase
}

func upgradeStatePath() string {
	return filepath.Join(os.Getenv("CCH_E2E_STACK_DIR"), "results", "upgrade-state.json")
}

// expensive spends about $0.06 on claude-sonnet-4-5 per request.
var expensive = mock.Behavior{InputTokens: 20000, OutputTokens: 100}

func stickyTurn(t *testing.T, st *upgradeState, note string) *result {
	t.Helper()
	before := finalRows(waitUsage(t, st.KeyID, 0, 0))
	st.History = append(st.History, map[string]any{"role": "user", "content": "upgrade conversation " + note})
	body := anthropicBody("claude-sonnet-4-5", "", true, st.Session)
	body["messages"] = st.History
	res := messages(t, st.Key, body)
	st.History = append(st.History, map[string]any{"role": "assistant", "content": "ok"})
	if res.Status == http.StatusOK {
		// A streamed turn updates the session binding while it is finalized,
		// after the client has read the last byte. Wait for the finalized log
		// row so the next turn does not race that write.
		waitUsage(t, st.KeyID, before+1, 15*time.Second)
	}
	return res
}

func finalRows(rows []cchapi.UsageLog) int {
	n := 0
	for _, r := range rows {
		if r.StatusCode != nil {
			n++
		}
	}
	return n
}

func TestUpgradeContinuity(t *testing.T) {
	phase := upgradePhase(t)
	switch phase {
	case "pre":
		upgradePre(t)
	case "post", "rollback":
		upgradePost(t, phase)
	default:
		t.Fatalf("unknown CCH_E2E_UPGRADE_PHASE %q", phase)
	}
}

func upgradePre(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, []providerSpec{
		{Name: "a", Type: "claude"},
		{Name: "b", Type: "claude"},
		{Name: "codex", Type: "codex"},
	}, nil, nil, worldOpts{persist: true})
	quota, err := api.CreateKey(ctx, w.UserID, map[string]any{"name": uniq("quota"), "providerGroup": w.Group, "limit5hUsd": 0.1})
	if err != nil {
		t.Fatalf("quota key: %v", err)
	}
	marker := "UPGRADEMARK" + runID
	if _, err := api.Create(ctx, "/api/v1/request-filters", map[string]any{
		"name": uniq("upg-body"), "scope": "body", "action": "text_replace", "matchType": "contains",
		"target": marker, "replacement": "UPGRADED", "priority": 1, "isEnabled": true,
		"bindingType": "groups", "groupTags": []any{w.Group},
	}); err != nil {
		t.Fatalf("filter: %v", err)
	}
	st := &upgradeState{
		Group: w.Group, Tags: w.Tags, ProviderIDs: map[string]int{}, UserID: w.UserID,
		KeyID: w.Key.ID, Key: w.Key.Secret, QuotaKeyID: quota.ID, QuotaKey: quota.Secret,
		Session: newSessionID(), FilterMarker: marker,
	}
	for name, p := range w.Providers {
		st.ProviderIDs[name] = p.ID
	}
	for i := 0; i < 3; i++ {
		res := stickyTurn(t, st, fmt.Sprintf("pre %d", i))
		if res.Status != http.StatusOK {
			t.Fatalf("sticky turn %d: %s", i, res)
		}
		tag := res.mockProvider()
		if st.StickyTag == "" {
			st.StickyTag = tag
		} else if tag != st.StickyTag {
			t.Fatalf("sticky moved before upgrade: %s -> %s", st.StickyTag, tag)
		}
	}
	res := messages(t, st.QuotaKey, anthropicBody("claude-sonnet-4-5", "spend"+directive(expensive), false, ""))
	if res.Status != http.StatusOK {
		t.Fatalf("quota spend: %s", res)
	}
	waitUsage(t, st.QuotaKeyID, 1, 15*time.Second)
	rows := waitUsage(t, st.KeyID, 3, 15*time.Second)
	st.UsageRows = len(rows)
	data, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(upgradeStatePath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("upgrade state -> %s", upgradeStatePath())
}

func upgradePost(t *testing.T, phase string) {
	data, err := os.ReadFile(upgradeStatePath())
	if err != nil {
		t.Fatalf("read upgrade state (run phase pre first): %v", err)
	}
	var st upgradeState
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	t.Run("history preserved", func(t *testing.T) {
		rows, err := api.UsageLogs(ctx, map[string]string{"keyId": strconv.Itoa(st.KeyID)})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) < st.UsageRows {
			t.Errorf("usage rows %d < %d before %s", len(rows), st.UsageRows, phase)
		}
	})

	t.Run("sticky session continues", func(t *testing.T) {
		res := stickyTurn(t, &st, phase)
		if res.Status != http.StatusOK {
			t.Fatalf("sticky turn after %s: %s", phase, res)
		}
		if res.mockProvider() != st.StickyTag {
			t.Errorf("sticky session moved across %s: %s -> %s", phase, st.StickyTag, res.mockProvider())
		}
	})

	t.Run("quota counters continue", func(t *testing.T) {
		if phase == "rollback" {
			t.Skip("quota already exhausted in post phase")
		}
		// $0.06 spent before; one more request crosses the $0.10 limit, after
		// which the key must be blocked. A reset counter would allow both.
		first := messages(t, st.QuotaKey, anthropicBody("claude-sonnet-4-5", "spend after upgrade"+directive(expensive), false, ""))
		if first.Status == http.StatusOK {
			waitUsage(t, st.QuotaKeyID, 2, 15*time.Second)
		}
		var blocked *result
		ok := eventually(10*time.Second, func() bool {
			blocked = messages(t, st.QuotaKey, anthropicBody("claude-sonnet-4-5", "should be blocked", false, ""))
			return blocked.Status == http.StatusPaymentRequired || blocked.Status == http.StatusTooManyRequests
		})
		observe(t, "firstSpendAfterUpgrade", first.Status)
		if !ok {
			t.Errorf("5h quota not enforced across upgrade (counter reset?): %s", blocked)
		}
	})

	t.Run("config preserved", func(t *testing.T) {
		res := messages(t, st.Key, anthropicBody("claude-sonnet-4-5", "filter "+st.FilterMarker, false, newSessionID()))
		if res.Status != http.StatusOK {
			t.Fatalf("request after %s: %s", phase, res)
		}
		recs := mockCtl.requests(t, res.mockProvider())
		last := recs[len(recs)-1]
		if !strings.Contains(last.Body, "UPGRADED") || strings.Contains(last.Body, st.FilterMarker) {
			t.Errorf("request filter lost across %s: %.200s", phase, last.Body)
		}
		resp := call(t, "/v1/responses", st.Key, responsesBody("gpt-5.1-codex", "codex after "+phase, true, ""))
		if resp.Status != http.StatusOK || resp.mockProvider() != st.Tags["codex"] {
			t.Errorf("codex route after %s: %s", phase, resp)
		}
	})

	t.Run("new writes work", func(t *testing.T) {
		k, err := api.CreateKey(ctx, st.UserID, map[string]any{"name": uniq("post-" + phase), "providerGroup": st.Group})
		if err != nil {
			t.Fatal(err)
		}
		if res := messages(t, k.Secret, anthropicBody("claude-sonnet-4-5", "new key after "+phase, false, "")); res.Status != http.StatusOK {
			t.Errorf("new key after %s: %s", phase, res)
		}
		rows := waitUsage(t, k.ID, 1, 15*time.Second)
		if len(rows) != 1 || rows[0].StatusCode == nil {
			t.Errorf("usage row for new key after %s: %+v", phase, rows)
		}
	})
}
