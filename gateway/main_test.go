package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// t.TempDir includes the full subtest name, which can push a Unix socket
// over the 103-byte path limit on macOS.
func testSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cch-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func TestControlProxy(t *testing.T) {
	socket := testSocket(t)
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

func TestNestingLimitBeforeProjection(t *testing.T) {
	nested := func(depth int) string {
		return "{\"extra\":" + strings.Repeat("[", depth-1) + "0" + strings.Repeat("]", depth-1) + "}"
	}
	quoted, _ := json.Marshal(strings.Repeat("\"\\[{", maxJSONDepth))
	wide := "[" + strings.Repeat("{},", maxJSONDepth) + "{}]"
	for _, raw := range []string{nested(maxJSONDepth), string(quoted), wide} {
		if _, ok := scanBudget([]byte(raw)); !json.Valid([]byte(raw)) || !ok {
			t.Fatalf("valid, shallow input refused (%d bytes)", len(raw))
		}
	}
	for _, body := range []string{nested(maxJSONDepth + 1), nested(maxProjectionBytes)} {
		s := &ingress.Storage{Limits: ingress.Limits{Directory: t.TempDir(), Spill: int64(len(body)), Compressed: int64(len(body)), Decoded: int64(len(body))}}
		g := &gateway{storage: s}
		for _, compressed := range []bool{false, true} {
			var data bytes.Buffer
			if compressed {
				encoder := gzip.NewWriter(&data)
				_, _ = io.WriteString(encoder, body)
				if err := encoder.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				data.WriteString(body)
			}
			r := httptest.NewRequest("POST", "/v1/messages", &data)
			if compressed {
				r.Header.Set("Content-Encoding", "gzip")
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			if w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_request_error") || len(g.bodies.entries) != 0 {
				t.Fatalf("nesting: status=%d %s", w.Code, w.Body.String())
			}
			// A rejected mapping must not consume the next request's budget.
			next, _, err := s.Load(httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat(" ", len(body)))))
			if err != nil {
				t.Fatal(err)
			}
			next.Close()
		}
	}
}

func TestUploadDeadlineReleasesSpillAndAllowsLongResponses(t *testing.T) {
	const size = maxProjectionBytes * 2
	storage := &ingress.Storage{Limits: ingress.Limits{Directory: t.TempDir(), Spill: size, Compressed: size, Decoded: size}}
	socket := testSocket(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	worker := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	})}
	go worker.Serve(listener)
	defer worker.Close()
	g := &gateway{storage: storage, node: nodeProxy(socket)}
	server := httptest.NewUnstartedServer(nil)
	server.Config = publicServer(g)
	if server.Config.ReadTimeout != 5*time.Minute {
		t.Fatalf("upload timeout = %v", server.Config.ReadTimeout)
	}
	server.Config.ReadTimeout = 300 * time.Millisecond
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Error(err)
				return
			}
			_, _ = io.WriteString(w, "start")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				t.Error("response canceled after a complete upload")
			case <-time.After(2 * server.Config.ReadTimeout):
				_, _ = io.WriteString(w, "end")
			}
			return
		}
		g.ServeHTTP(w, r)
	})
	server.Start()
	defer server.Close()

	for _, tc := range []struct{ path, encoding string }{
		{"/v1/messages", "identity"}, {"/v1/messages", "gzip"}, {"/v1/images/edits", "identity"},
	} {
		t.Run(tc.path+"/"+tc.encoding, func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			partial := strings.Repeat("x", size-1)
			if tc.encoding == "gzip" {
				partial = "\x1f\x8b"
			}
			_, err = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: localhost\r\nContent-Encoding: %s\r\nContent-Length: %d\r\n\r\n%s", tc.path, tc.encoding, size, partial)
			if err != nil {
				t.Fatal(err)
			}
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != http.StatusRequestTimeout || !res.Close {
				t.Fatalf("timeout response = %s, close = %v", res.Status, res.Close)
			}
			// A new request must be able to reserve the entire budget.
			next, _, err := storage.Load(httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("y", size))))
			if err != nil {
				t.Fatal(err)
			}
			next.Close()
		})
	}
	res, err := server.Client().Post(server.URL+"/stream", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if data, err := io.ReadAll(res.Body); err != nil || string(data) != "startend" {
		t.Fatalf("response = %q, err = %v", data, err)
	}
}

func TestUnavailableControl(t *testing.T) {
	g := gateway{node: nodeProxy(testSocket(t))}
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
	defer res.Body.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("slow client kept the response handler open")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("public write deadline did not release the slow client")
	}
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
	if err := run([]string{"false"}); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("expected address already in use, got %v", err)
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

func TestShutdownTimeout(t *testing.T) {
	for _, tc := range []struct {
		worker, cluster string
		want            time.Duration
	}{
		{"", "", 35 * time.Second},
		{" ", "  ", 35 * time.Second},
		{"0", "0", 35 * time.Second},
		{"60000", "", 67 * time.Second},
		{"1e3", "40000", 42 * time.Second},
		{"15000", "10000", 17 * time.Second},
	} {
		t.Setenv("SHUTDOWN_HARD_EXIT_MS", tc.worker)
		t.Setenv("CCH_MULTICORE_SHUTDOWN_TIMEOUT_MS", tc.cluster)
		if got := shutdownTimeout(); got != tc.want {
			t.Errorf("worker=%q cluster=%q: got %v, want %v", tc.worker, tc.cluster, got, tc.want)
		}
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

func TestInlineUploadCanReuseBudgetWhileResponseIsOpen(t *testing.T) {
	socket := testSocket(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	worker := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})}
	go worker.Serve(listener)
	defer worker.Close()
	storage := &ingress.Storage{Limits: ingress.Limits{UploadBuffer: maxProjectionBytes}}
	srv := httptest.NewServer(&gateway{storage: storage, node: nodeProxy(socket)})
	defer srv.Close()
	defer close(release)
	client := srv.Client()
	client.Timeout = 5 * time.Second
	raw := strings.Repeat("a", maxProjectionBytes)
	for range 2 {
		res, err := client.Post(srv.URL+"/v1/messages", "application/json", strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("upload did not return capacity before stream completion: %s", res.Status)
		}
	}
}

func TestIndexBudgetHeldUntilFinalReference(t *testing.T) {
	s := &ingress.Storage{Limits: ingress.Limits{Directory: t.TempDir(), Spill: 2 << 20, UploadBuffer: 1 << 20}}
	g := &gateway{storage: s}
	dense := "{\"x\":[" + strings.Repeat("{},", 50000) + "{}]}"
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest("POST", "/v1/messages", strings.NewReader(dense)))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("dense index status=%d", w.Code)
	}

	raw := "{\"padding\":\"" + strings.Repeat("[:{", 50000) + "\"}"
	b, wire, err := s.Load(httptest.NewRequest("POST", "/", strings.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	n, ok := scanBudget(b.Raw)
	if !ok || n > 32768 || !b.ReserveIndex(s.UploadBuffer) {
		t.Fatalf("media budget %d", n)
	}
	entry := g.bodies.add(b, wire)
	held := g.bodies.acquire(entry.id)
	g.bodies.remove(entry.id)
	load := func() error {
		b, _, err := s.Load(httptest.NewRequest("POST", "/", strings.NewReader("x")))
		if b != nil {
			b.Close()
		}
		return err
	}
	if load() != ingress.ErrStorage {
		t.Fatal("index lease released early")
	}
	g.bodies.release(held)
	if err := load(); err != nil {
		t.Fatal(err)
	}
}

func TestSparseIndexAndSurrogates(t *testing.T) {
	raw := []byte("[" + strings.Repeat("0,"+strings.Repeat(" ", 131), 2000) + "0]")
	if n, ok := scanBudget(raw); !ok || n < 2000*20 {
		t.Fatal(n)
	}
	if !hasSurrogateEscape([]byte("\\ud800")) || hasSurrogateEscape([]byte("\\\\udata")) {
		t.Fatal("escaped surrogate")
	}
}
