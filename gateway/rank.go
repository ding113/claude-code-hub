package main

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/CCH-HQ/llm-routing-core/strategy"
)

// CCH owns eligibility (group visibility, quota, circuit and schedule). The
// core owns the actual priority and weighted draw, including on failover.
// Stable keys are provider IDs. The seed must be fresh even for identical
// prompts, since session affinity has already been resolved by the host.
type candidate struct {
	ID       int `json:"id"`
	Priority int `json:"priority"`
	Weight   int `json:"weight"`
}

func chooseProvider(eligible []candidate, seed string) int {
	manual := make([]strategy.ManualCandidate, len(eligible))
	top := eligible[0].Priority
	positive := false
	for i, c := range eligible {
		if c.Priority < top {
			top, positive = c.Priority, false
		}
		if c.Priority == top && c.Weight > 0 {
			positive = true
		}
		manual[i] = strategy.ManualCandidate{
			Priority: c.Priority, Weight: c.Weight, StableKey: strconv.Itoa(c.ID),
		}
	}
	// v0.9.8 gives an all-zero tier uniform odds. A zero-weight provider
	// must never win while a positive-weight peer in that tier is eligible.
	order := strategy.RankManual(manual, strategy.ManualModePriorityWeighted, !positive, seed)
	return eligible[order[0]].ID
}

func rank(w http.ResponseWriter, r *http.Request) {
	var candidates []candidate
	if err := json.NewDecoder(r.Body).Decode(&candidates); err != nil || len(candidates) == 0 {
		http.Error(w, "invalid candidate set", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(chooseProvider(candidates, rand.Text()))
}
