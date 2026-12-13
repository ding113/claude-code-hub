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
	Group            string            `json:"group"`
	Tags             map[string]string `json:"tags"`
	ProviderIDs      map[string]int    `json:"providerIds"`
	UserID           int               `json:"userId"`
	KeyID            int               `json:"keyId"`
	Key              string            `json:"key"`
	QuotaKeyID       int               `json:"quotaKeyId"`
	QuotaRefreshAt   time.Time         `json:"quotaRefreshAt"`
	QuotaKey         string            `json:"quotaKey"`
	Session          string            `json:"session"`
	StickyTag        string            `json:"stickyTag"`
	History          []any             `json:"history"`
	UsageIDs         []int             `json:"usageIds"`
	CandidateKey     cchapi.Key        `json:"candidateKey"`
	CandidateUsageID int               `json:"candidateUsageId"`
	FilterMarker     string            `json:"filterMarker"`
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
		requireUsage(t, st.KeyID, before+1, 15*time.Second)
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
	recordQuotaSpend(t, st, 1)
	saveState(t, st, 3)
}

// Each spend exceeds the default 5% Redis lease slice. Until the lease
// refreshes, a 402 alone does not tell us whether the 5h limit was reached.
// Verify the persisted spend and let the next image read a fresh snapshot.
func recordQuotaSpend(t *testing.T, st *upgradeState, count int) {
	t.Helper()
	rows := requireUsage(t, st.QuotaKeyID, count, 15*time.Second)
	var total float64
	for _, row := range rows {
		if deref(row.StatusCode) != http.StatusOK || row.CostUSD == nil {
			t.Fatalf("missing completed spend on row %d", row.ID)
		}
		cost, err := strconv.ParseFloat(*row.CostUSD, 64)
		if err != nil || cost <= 0 {
			t.Fatalf("invalid cost on row %d", row.ID)
		}
		total += cost
	}
	if len(rows) != count || (count == 1 && total >= 0.1) || (count == 2 && total < 0.1) {
		t.Fatalf("unexpected spend $%.6f across %d rows", total, len(rows))
	}
	observe(t, "spentOnQuotaKey", total)
	settings, err := api.SystemSettings(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	seconds, _ := settings["quotaDbRefreshIntervalSeconds"].(float64)
	if seconds <= 0 {
		seconds = 10
	}
	st.QuotaRefreshAt = time.Now().Add(time.Duration(seconds+1) * time.Second)
}

func saveState(t *testing.T, st *upgradeState, count int) {
	t.Helper()
	rows := requireUsage(t, st.KeyID, count, 20*time.Second)
	st.UsageIDs = nil
	for _, row := range rows {
		if row.StatusCode == nil || *row.StatusCode != http.StatusOK {
			t.Fatalf("turn %d has not completed successfully", row.ID)
		}
		st.UsageIDs = append(st.UsageIDs, row.ID)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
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
		found := make(map[int]bool)
		for _, row := range rows {
			found[row.ID] = row.StatusCode != nil && *row.StatusCode == http.StatusOK
		}
		for _, id := range st.UsageIDs {
			if !found[id] {
				t.Errorf("missing completed row %d after %s", id, phase)
			}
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
		if phase == "post" {
			time.Sleep(time.Until(st.QuotaRefreshAt))
			// One request crosses the limit after the 0.9.8 spend. A reset
			// counter would allow another request.
			first := messages(t, st.QuotaKey, anthropicBody("claude-sonnet-4-5", "spend after upgrade"+directive(expensive), false, ""))
			observe(t, "firstSpendAfterUpgrade", first.Status)
			if first.Status != http.StatusOK {
				t.Fatalf("could not spend remaining quota: %s", first)
			}
			recordQuotaSpend(t, &st, 2)
		}
		// A depleted short-lived lease would also reject a request if the
		// database had forgotten the old spend. Require a fresh decision.
		time.Sleep(time.Until(st.QuotaRefreshAt))
		blocked := messages(t, st.QuotaKey, anthropicBody("claude-sonnet-4-5", "should be blocked", false, ""))
		if blocked.Status != http.StatusPaymentRequired && blocked.Status != http.StatusTooManyRequests {
			t.Errorf("5h quota not enforced across %s: %s", phase, blocked)
		}
	})

	t.Run("config preserved", func(t *testing.T) {
		res := messages(t, st.Key, anthropicBody("claude-sonnet-4-5", "filter "+st.FilterMarker, false, newSessionID()))
		if res.Status != http.StatusOK {
			t.Fatalf("request after %s: %s", phase, res)
		}
		recs := mockCtl.requests(t, res.mockProvider())
		if len(recs) == 0 {
			t.Fatal("missing upstream request")
		}
		last := recs[len(recs)-1]
		if !strings.Contains(last.Body, "UPGRADED") || strings.Contains(last.Body, st.FilterMarker) {
			t.Errorf("request filter lost across %s: %.200s", phase, last.Body)
		}
		resp := call(t, "/v1/responses", st.Key, responsesBody("gpt-5.1-codex", "codex after "+phase, true, ""))
		if resp.Status != http.StatusOK || resp.mockProvider() != st.Tags["codex"] {
			t.Errorf("codex route after %s: %s", phase, resp)
		}
	})

	if phase == "rollback" {
		t.Run("candidate writes survive rollback", func(t *testing.T) {
			k := st.CandidateKey
			if k.ID == 0 || k.Secret == "" || st.CandidateUsageID == 0 {
				t.Fatal("missing candidate state")
			}
			rows := requireUsage(t, k.ID, 1, 15*time.Second)
			if len(rows) != 1 || rows[0].ID != st.CandidateUsageID || deref(rows[0].StatusCode) != http.StatusOK {
				t.Fatalf("missing completed candidate usage row %d", st.CandidateUsageID)
			}
			if res := messages(t, k.Secret, anthropicBody("claude-sonnet-4-5", "candidate key after rollback", false, "")); res.Status != http.StatusOK {
				t.Fatalf("candidate key after rollback: %s", res)
			}
			requireUsage(t, k.ID, 2, 15*time.Second)
		})
	}
	t.Run("new writes work", func(t *testing.T) {
		k, err := api.CreateKey(ctx, st.UserID, map[string]any{"name": uniq("post-" + phase), "providerGroup": st.Group})
		if err != nil {
			t.Fatal(err)
		}
		if res := messages(t, k.Secret, anthropicBody("claude-sonnet-4-5", "new key after "+phase, false, "")); res.Status != http.StatusOK {
			t.Errorf("new key after %s: %s", phase, res)
		}
		rows := requireUsage(t, k.ID, 1, 15*time.Second)
		if len(rows) != 1 || deref(rows[0].StatusCode) != http.StatusOK {
			t.Fatalf("missing successful usage row after %s", phase)
		}
		if phase == "post" {
			st.CandidateKey, st.CandidateUsageID = k, rows[0].ID
		}
	})
	if phase == "post" && !t.Failed() {
		// A sticky turn and two requests checking the stored configuration.
		saveState(t, &st, len(st.UsageIDs)+3)
	}
}
