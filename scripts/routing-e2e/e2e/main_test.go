// Package e2e is the black-box routing suite. It drives a running CCH stack
// (see ../run.sh) only through its public HTTP surface: the management API for
// seeding and inspection, and the proxy endpoints for traffic. The same suite
// must pass unchanged against the 0.9.8 baseline and the candidate image.
//
// Required env (printed by `run.sh env <stack>`):
//
//	CCH_E2E_BASE_URL       app base URL, e.g. http://127.0.0.1:23180
//	CCH_E2E_ADMIN_TOKEN    ADMIN_TOKEN of the stack
//	CCH_E2E_MOCK_CONTROL   mock control API, e.g. http://127.0.0.1:23190
//	CCH_E2E_MOCK_UPSTREAM  mock data URL as seen from the app, e.g. http://mock:8080
//
// The suite skips when CCH_E2E_BASE_URL is unset so `go test ./...` stays
// usable without a stack.
package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/cchapi"
)

var (
	baseURL      string
	mockUpstream string
	api          *cchapi.Client
	mockCtl      *mockControl
	runID        string
	httpClient   *http.Client
	candidate    bool
)

func TestMain(m *testing.M) {
	baseURL = os.Getenv("CCH_E2E_BASE_URL")
	if baseURL == "" {
		fmt.Println("routing e2e: CCH_E2E_BASE_URL not set, skipping (start a stack with run.sh up)")
		os.Exit(0)
	}
	token := mustEnv("CCH_E2E_ADMIN_TOKEN")
	mockUpstream = mustEnv("CCH_E2E_MOCK_UPSTREAM")
	api = cchapi.New(baseURL, token)
	mockCtl = newMockControl(mustEnv("CCH_E2E_MOCK_CONTROL"))

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxIdleConnsPerHost = 64
	transport.DisableCompression = true
	httpClient = &http.Client{Transport: transport, Timeout: 5 * time.Minute}

	appVersion := fetchAppVersion()
	var err error
	candidate, err = candidateChecks(os.Getenv("CCH_E2E_TARGET"), os.Getenv("CCH_E2E_IMAGE"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	b := make([]byte, 4)
	_, _ = rand.Read(b)
	runID = "e2e" + hex.EncodeToString(b)
	fmt.Printf("routing e2e: run %s against %s (CCH %s, candidate checks %t)\n", runID, baseURL, appVersion, candidate)
	os.Exit(m.Run())
}

// fetchAppVersion reads the version from the health probe compose uses.
func fetchAppVersion() string {
	resp, err := httpClient.Get(baseURL + "/api/actions/health")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var body struct {
		Version string `json:"version"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return body.Version
}

// Source builds may still report the previous release. Only relax
// assertions for the known baseline image or an explicit baseline run.
func candidateChecks(target, image string) (bool, error) {
	switch target {
	case "baseline":
		return false, nil
	case "candidate":
		return true, nil
	case "":
		return image != "ghcr.io/ding113/claude-code-hub:v0.9.8", nil
	default:
		return false, fmt.Errorf("unknown CCH_E2E_TARGET %q", target)
	}
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		fmt.Fprintf(os.Stderr, "routing e2e: %s is required\n", key)
		os.Exit(2)
	}
	return v
}
