package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/gateway/internal/ingress"
)

func TestControlProxy(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "node")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	g := &gateway{node: nodeProxy(socket), storage: &ingress.Storage{Limits: ingress.Limits{Spill: 512 << 10, Compressed: 512 << 10, Decoded: 512 << 10}}}
	g.node.ModifyResponse = g.attach
	type request struct {
		Owner  string
		Length int
		Size   int
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "client.example" || r.Header.Get("X-Forwarded-For") != "127.0.0.2" || r.URL.RawQuery != "foo=1&bar=2" {
			t.Errorf("changed public request %s %s %v", r.Host, r.URL, r.Header)
		}
		if r.Header.Get("X-Cch-Internal-Secret") != "" || r.Header.Get(streamHeader) != "" || r.Header.Get("X-Cch-Client-Transport") != "" {
			t.Errorf("received forged headers %v", r.Header)
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		input := request{Owner: r.Header.Get(bodyHeader), Length: len(data)}
		if entry := g.bodies.acquire(input.Owner); entry != nil {
			input.Size = len(entry.bytes.Raw)
			g.bodies.release(entry)
		}
		w.Header().Set(bodyHeader, input.Owner)
		_ = json.NewEncoder(w).Encode(input)
	})}
	t.Cleanup(func() { _ = server.Close() })
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	for _, tt := range []struct {
		path            string
		size            int
		media, encoding string
		status          int
		want            string
	}{
		{"/v1/messages", maxProjectionBytes, "application/json", "identity", 200, "inline"},
		{"/v1/responses", maxProjectionBytes + 1, "application/vnd.example+json", "", 200, "ref"},
		{"/v1beta/models/g:generateContent", maxProjectionBytes + 1, "", "", 200, "ref"},
		{"/api/v1/health", 5, "", "", 200, "other"},
		{"/v1/messages", 5, "text/plain", "", 200, "other"},
		{"/v1/messages", 5, "", "unknown", 200, "other"},
		{"/v1/chat/completions", 5, "", "gzip", 400, ""},
		{"/v1/chat/completions", 1 << 20, "", "", 429, ""},
	} {
		r := httptest.NewRequest("POST", "http://client.example"+tt.path+"?foo=1&bar=2", strings.NewReader(strings.Repeat("z", tt.size)))
		r.Header.Set("Content-Type", tt.media)
		r.Header.Set("Content-Encoding", tt.encoding)
		r.Header.Set("X-Forwarded-For", "127.0.0.2")
		r.Header.Set("Connection", bodyHeader)
		for _, key := range []string{bodyHeader, streamHeader, "X-Cch-Internal-Secret", "X-Cch-Client-Transport"} {
			r.Header.Set(key, "fake")
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != tt.status || w.Header().Get(bodyHeader) != "" {
			t.Fatalf("%v: %d %v", tt, w.Code, w.Header())
		}
		if tt.status != 200 {
			continue
		}
		var got request
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Owner == "fake" || g.bodies.acquire(got.Owner) != nil {
			t.Fatal(got)
		}
		switch tt.want {
		case "inline":
			if !strings.HasPrefix(got.Owner, "inline-") || got.Length != tt.size {
				t.Fatal(got)
			}
		case "ref":
			if got.Owner == "" || got.Length != 0 || got.Size != tt.size {
				t.Fatal(got)
			}
		case "other":
			if got.Owner != "" || got.Length != tt.size {
				t.Fatal(got)
			}
		}
	}
}

func TestUnavailableControl(t *testing.T) {
	g := gateway{node: nodeProxy(filepath.Join(t.TempDir(), "missing"))}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/health", nil))
	if w.Code != 503 || strings.Contains(w.Body.String(), "missing") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestSlowPublicWriterHasDeadline(t *testing.T) {
	done := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bounded := &deadlineResponseWriter{ResponseWriter: w, timeout: 30 * time.Millisecond}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		chunk := make([]byte, 32<<10)
		for range 4096 {
			if _, err := bounded.Write(chunk); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}))
	defer server.Close()

	res, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("slow client kept the response handler open")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("public write deadline did not release the slow client")
	}
	_ = res.Body.Close()
}

func TestSupervisor(t *testing.T) {
	t.Setenv("HOSTNAME", "127.0.0.1")
	t.Setenv("PORT", "invalid")
	if run(nil) == nil || run([]string{"nonexistent"}) == nil {
		t.Fatal("accepted invalid arguments")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	t.Setenv("PORT", port)
	if run([]string{"false"}) == nil {
		t.Fatal("accepted address already in use")
	}
	_ = l.Close()
	if run([]string{filepath.Join(t.TempDir(), "unavailable")}) == nil {
		t.Fatal("failed to start child")
	}
	if err := run([]string{"sh", "-c", `test -S "$CCH_ROUTING_SOCKET" && test -n "$CCH_CONTROL_SOCKET"`}); err == nil || !strings.Contains(err.Error(), "unexpectedly: <nil>") {
		t.Fatalf("supervisor did not exit with child: %v", err)
	}
}

// The helper runs in its own process so that the real listener and signal
// path can be exercised without signaling the test runner.
func TestDrainWorker(t *testing.T) {
	if os.Getenv("CCH_TEST_DRAIN_CHILD") != "1" {
		return
	}
	ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("unix", os.Getenv("CCH_CONTROL_SOCKET"))
	if err != nil {
		t.Fatal(err)
	}
	s := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "start")
		w.(http.Flusher).Flush()
		<-ctx.Done()
		_, _ = io.WriteString(w, "end")
	})}
	go func() { _ = s.Serve(listener) }()
	<-ctx.Done()
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestGracefulShutdown(t *testing.T) {
	addr, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, port, _ := net.SplitHostPort(addr.Addr().String())
	_ = addr.Close()
	t.Setenv("HOSTNAME", host)
	t.Setenv("PORT", port)
	t.Setenv("CCH_TEST_DRAIN_CHILD", "1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- supervise(ctx, []string{exe, "-test.run=^TestDrainWorker$"}) }()
	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		res, err := client.Get("http://" + addr.Addr().String() + "/v1/messages")
		if err == nil {
			if res.StatusCode == 200 {
				prefix := make([]byte, 5)
				if _, err := io.ReadFull(res.Body, prefix); err != nil || string(prefix) != "start" {
					t.Fatal(err, string(prefix))
				}
				cancel()
				tail, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || string(tail) != "end" {
					t.Fatal(err, string(tail))
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				return
			}
			res.Body.Close()
		}
		select {
		case err := <-done:
			t.Fatal(err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Fatal("control server did not start")
}
