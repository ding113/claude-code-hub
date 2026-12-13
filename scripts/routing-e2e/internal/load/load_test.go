package load

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
)

// fakeGateway forwards /v1/messages straight to the mock, standing in for CCH.
func fakeGateway(t *testing.T) *httptest.Server {
	t.Helper()
	m := mock.NewServer(mock.Options{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "sk-test" {
			http.Error(w, `{"error":{"type":"authentication_error"}}`, http.StatusUnauthorized)
			return
		}
		r.Header.Set("x-api-key", "mock-gw")
		m.Data().ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunStreamAndNonStream(t *testing.T) {
	gw := fakeGateway(t)
	for _, stream := range []bool{false, true} {
		s := Run(context.Background(), Config{
			BaseURL: gw.URL, Key: "sk-test", Concurrency: 4, Duration: 2 * time.Second,
			MaxRequestsPerWorker: 5, Stream: stream, BodyBytes: 1024, RampUp: 10 * time.Millisecond,
			Upstream: mock.Behavior{Chunks: 4, IntervalMillis: 5, TTFBMillis: 5},
		})
		if s.Requests != 20 || s.OK != 20 || s.ErrorRate != 0 {
			t.Fatalf("stream=%v summary %+v", stream, s)
		}
		if s.TTFB.P50 <= 0 || s.Total.Max < s.Total.P50 || s.PeakInflight < 1 || s.RPS <= 0 {
			t.Errorf("stream=%v latency %+v", stream, s)
		}
	}
}

func TestRunErrors(t *testing.T) {
	gw := fakeGateway(t)
	s := Run(context.Background(), Config{
		BaseURL: gw.URL, Key: "wrong", Concurrency: 2, Duration: time.Second, MaxRequestsPerWorker: 3,
	})
	if s.OK != 0 || s.Errors["http_401"] != 6 || s.ErrorRate != 1 {
		t.Fatalf("auth errors %+v", s)
	}
	s = Run(context.Background(), Config{
		BaseURL: gw.URL, Key: "sk-test", Concurrency: 1, Duration: 2 * time.Second, MaxRequestsPerWorker: 2, Stream: true,
		Upstream: mock.Behavior{Chunks: 5, DropAfter: 2},
	})
	if s.OK != 0 || s.Errors["stream_incomplete"]+s.Errors["unexpected_eof"]+s.Errors["eof"] != 2 {
		t.Fatalf("drop errors %+v", s)
	}
	s = Run(context.Background(), Config{
		BaseURL: "http://127.0.0.1:1", Key: "k", Concurrency: 1, Duration: time.Second, MaxRequestsPerWorker: 1,
	})
	if s.OK != 0 || len(s.Errors) != 1 {
		t.Fatalf("refused %+v", s)
	}
}

func TestHelpers(t *testing.T) {
	ttfb, total := scripted(mock.Behavior{TTFBMillis: 100, Chunks: 3, IntervalMillis: 50}, true)
	if ttfb != 100*time.Millisecond || total != 200*time.Millisecond {
		t.Errorf("scripted %s %s", ttfb, total)
	}
	if l := percentiles(nil); l != (Latency{}) {
		t.Errorf("empty percentiles %+v", l)
	}
	l := percentiles([]time.Duration{3 * time.Millisecond, time.Millisecond, 2 * time.Millisecond})
	if l.P50 != 2 || l.Max != 3 {
		t.Errorf("percentiles %+v", l)
	}
	for err, want := range map[string]string{"connection reset by peer": "conn_reset", "unexpected EOF x": "eof", "weird": "transport"} {
		if got := classify(errString(err)); got != want {
			t.Errorf("classify(%q) = %s, want %s", err, got, want)
		}
	}
	body := string(buildBody(Config{Model: "m", Upstream: mock.Behavior{Chunks: 2}}, 1, 2, "pad"))
	if !strings.Contains(body, "MOCKCTL[chunks=2]") || !strings.Contains(body, "pad") {
		t.Errorf("body %s", body)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestResponseTiming(t *testing.T) {
	_, total := scripted(mock.Behavior{IntervalMillis: 25}, true)
	if total != 50*time.Millisecond {
		t.Fatalf("mock defaults: %s", total)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{"))
		w.(http.Flusher).Flush()
		time.Sleep(80 * time.Millisecond)
		_, _ = w.Write([]byte("}"))
	}))
	defer srv.Close()
	got := doOne(t.Context(), srv.Client(), Config{BaseURL: srv.URL}, nil)
	if !got.Complete || got.Total-got.TTFB < 30*time.Millisecond {
		t.Fatalf("first byte was not measured separately: %+v", got)
	}
}
