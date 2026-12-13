package e2e

import (
	"encoding/json"
	"os"
	"sync"
	"testing"
)

// Observations record edge-case behavior that is not a fixed product contract
// (for example the exact status after an upstream stall) so baseline and
// candidate runs can be diffed with `run.sh compare`. Assertions still guard
// the parts that are contracts.

var observeMu sync.Mutex

type observation struct {
	Test  string `json:"test"`
	Name  string `json:"name"`
	Value any    `json:"value"`
}

// observe logs a named value and appends it to $CCH_E2E_OBSERVE_FILE when set.
func observe(t *testing.T, name string, value any) {
	t.Helper()
	t.Logf("observe %s = %v", name, value)
	path := os.Getenv("CCH_E2E_OBSERVE_FILE")
	if path == "" {
		return
	}
	data, err := json.Marshal(observation{Test: t.Name(), Name: name, Value: value})
	if err != nil {
		t.Errorf("observe %s: %v", name, err)
		return
	}
	observeMu.Lock()
	defer observeMu.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Errorf("observe %s: %v", name, err)
		return
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		t.Errorf("write observation %s: %v", name, err)
	}
	if err := f.Close(); err != nil {
		t.Errorf("close observation %s: %v", name, err)
	}
}

// outcome summarizes a result for observations without volatile details.
func outcome(r *result) map[string]any {
	out := map[string]any{"status": r.Status, "events": len(r.Events) > 0}
	if len(r.Events) > 0 {
		out["lastEvent"] = r.lastEvent().Name
	}
	if r.StreamErr != nil {
		out["streamErr"] = true
	}
	if typ, code := errorInfo(r.Body); typ != "" || code != "" {
		out["errorType"], out["errorCode"] = typ, code
	}
	return out
}
