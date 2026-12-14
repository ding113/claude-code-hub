package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func wireRequest(t *testing.T, a attempt, body string) *http.Request {
	t.Helper()
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/forward", bytes.NewReader(append(data, body...)))
	r.Header.Set("X-Cch-Metadata-Bytes", strconv.Itoa(len(data)))
	return r
}

type closeCheckedBody struct{ io.ReadCloser }

func (b *closeCheckedBody) Read(p []byte) (int, error) {
	if b.ReadCloser == nil {
		return 0, io.ErrClosedPipe
	}
	return b.ReadCloser.Read(p)
}

func (b *closeCheckedBody) Close() error {
	if b.ReadCloser == nil {
		return nil
	}
	err := b.ReadCloser.Close()
	b.ReadCloser = nil
	return err
}

func TestAttemptFraming(t *testing.T) {
	g := &gateway{upstream: newTransportPool()}
	const target = "https://example.invalid/v1/complete?x=1"
	// Even after net/http closes the control upload on an early response,
	// the final transport read must see EOF without touching that upload.
	r := wireRequest(t, attempt{URL: target, Method: "POST", HTTP2: true}, "prompt")
	r.Body = &closeCheckedBody{r.Body}
	up, transport, err := g.prepare(r, &attempt{})
	if err != nil || transport != g.upstream.http2 {
		t.Fatal(err)
	}
	p := make([]byte, up.ContentLength)
	if _, err := io.ReadFull(up.Body, p); err != nil || string(p) != "prompt" {
		t.Fatal(err, string(p))
	}
	_ = r.Body.Close()
	if n, err := up.Body.Read(p); n != 0 || err != io.EOF {
		t.Fatalf("read past framing boundary: %d %v", n, err)
	}
	_ = up.Body.Close()
	for _, invalid := range []*http.Request{
		httptest.NewRequest("POST", "/", nil),
		wireRequest(t, attempt{URL: "http://name:pass@example.invalid"}, ""),
		wireRequest(t, attempt{URL: "file:///tmp/file"}, ""),
		wireRequest(t, attempt{URL: target, Body: &bodyReference{ID: "stale"}}, ""),
		wireRequest(t, attempt{URL: target, Method: "invalid method"}, ""),
	} {
		w := httptest.NewRecorder()
		g.forward(w, invalid)
		if w.Code != 400 || w.Header().Get(transportError) != "invalid_request" {
			t.Fatal(w.Code, w.Header())
		}
	}
}

func TestSingleAttempt(t *testing.T) {
	g := &gateway{upstream: newTransportPool()}
	entry := storeFixture(t, g, `{"model":"a","messages":[1]}`)
	for _, status := range []int{200, 307, 400, 418, 429, 529} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RequestURI() != "/api/test?a=b" || r.Method != "POST" || r.Header.Get("User-Agent") != "" ||
					r.Header.Get("X-Ignore") != "" || r.Header.Get(bodyHeader) != "" || r.Header.Get("X-Valid") != "ok" {
					t.Errorf("unexpected request %v", r.Header)
				}
				data, err := io.ReadAll(r.Body)
				if err != nil || string(data) != `{"model":"b","messages":[1]}` || r.ContentLength != int64(len(data)) {
					t.Errorf("body=%s err=%v", data, err)
				}
				w.Header().Set("Location", "/elsewhere")
				w.Header().Set(streamHeader, "fake")
				w.Header().Set(transportError, "fake")
				w.WriteHeader(status)
				_, _ = w.Write([]byte("upstream"))
			}))
			defer upstream.Close()
			w := httptest.NewRecorder()
			g.forward(w, wireRequest(t, attempt{
				URL: upstream.URL + "/api/test?a=b", Method: "POST",
				Headers: map[string]string{bodyHeader: "fake", "connection": "x-ignore", "X-Ignore": "1", "X-Valid": "ok"},
				Body:    &bodyReference{ID: entry.id, Replace: map[string]json.RawMessage{"model": json.RawMessage(`"b"`)}},
			}, ""))
			if w.Code != status || w.Header().Get("Location") != "/elsewhere" || w.Header().Get(transportError) != "" || w.Header().Get(streamHeader) != "" || w.Body.String() != "upstream" {
				t.Fatalf("%d: %v %q", w.Code, w.Header(), w.Body)
			}
		})
	}
}

func TestResetBeforeHeadersKeepsHTTP2Fallback(t *testing.T) {
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 2 || r.URL.Path == "/close" {
			panic(http.ErrAbortHandler) // RST_STREAM on HTTP/2, close on HTTP/1.1
		}
		_, _ = io.WriteString(w, r.Proto)
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	g := &gateway{upstream: newTransportPool()}
	trusted := upstream.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	for _, transport := range []*http.Transport{g.upstream.http1, g.upstream.http2} {
		transport.TLSClientConfig = &tls.Config{RootCAs: trusted}
		t.Cleanup(transport.CloseIdleConnections)
	}
	for _, tc := range []struct {
		h2         bool
		path, code string
	}{
		{true, "/", "ERR_HTTP2_ERROR"},
		{false, "/", ""},
		{false, "/close", "UND_ERR_SOCKET"},
	} {
		w := httptest.NewRecorder()
		g.forward(w, wireRequest(t, attempt{URL: upstream.URL + tc.path, Method: "POST", HTTP2: tc.h2}, "{}"))
		if w.Header().Get(transportError) != tc.code || (tc.code == "" && w.Body.String() != "HTTP/1.1") {
			t.Errorf("%+v: %d %v %q", tc, w.Code, w.Header(), w.Body)
		}
	}
}

func TestTimeoutFromEnv(t *testing.T) {
	const key = "CCH_TEST_TIMEOUT"
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	const fallback = 10 * time.Minute
	if got := timeoutFromEnv(key, fallback); got != fallback {
		t.Fatal(got)
	}
	for text, want := range map[string]time.Duration{
		"1e3": time.Second, " 1000 ": time.Second, "1.5": 1500 * time.Microsecond,
		"0": 0, "": 0, "0xA": 10 * time.Millisecond, "0b10": 2 * time.Millisecond,
		"NaN": fallback, "1_000": fallback, "-1": fallback, "+Inf": fallback,
		"9223372036855": fallback, "4ms": fallback,
	} {
		t.Setenv(key, text)
		if got := timeoutFromEnv(key, fallback); got != want {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
}

func TestTimeoutAndTruncation(t *testing.T) {
	t.Setenv("FETCH_HEADERS_TIMEOUT", "5000")
	t.Setenv("FETCH_BODY_TIMEOUT", "30")
	conn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/headers" {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("start"))
			w.(http.Flusher).Flush()
		}
		if r.URL.Path != "/cut" {
			<-r.Context().Done()
		}
	}))
	defer conn.Close()
	for _, path := range []string{"/headers", "/idle", "/cut"} {
		t.Run(path, func(t *testing.T) {
			if path == "/headers" {
				t.Setenv("FETCH_HEADERS_TIMEOUT", "30")
			}
			g := &gateway{upstream: newTransportPool()}
			controller := httptest.NewServer(http.HandlerFunc(g.forward))
			defer controller.Close()
			r := wireRequest(t, attempt{URL: conn.URL + path, Method: "GET"}, "")
			req, _ := http.NewRequest("POST", controller.URL, r.Body)
			req.Header = r.Header
			req.ContentLength = r.ContentLength
			res, err := controller.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			if path == "/headers" {
				if res.StatusCode != 502 || res.Header.Get(transportError) != "UND_ERR_HEADERS_TIMEOUT" {
					t.Fatal(res)
				}
			} else if !errors.Is(err, io.ErrUnexpectedEOF) || string(data) != "start" {
				t.Fatal(err, string(data))
			}
		})
	}
}

func TestEarlyReplyStreamingUpload(t *testing.T) {
	g := &gateway{upstream: newTransportPool()}
	var wg sync.WaitGroup
	start := make(chan struct{})
	var once sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		once.Do(func() { close(start) })
		data, err := io.ReadAll(r.Body)
		if err != nil || len(data) != 256<<10 {
			t.Errorf("upstream %d bytes, %v", len(data), err)
		}
		_, _ = w.Write([]byte("done"))
	}))
	defer upstream.Close()
	controller := httptest.NewServer(http.HandlerFunc(g.forward))
	defer controller.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	meta, _ := json.Marshal(attempt{URL: upstream.URL, Method: "POST"})
	r, w := io.Pipe()
	defer r.Close()
	wg.Go(func() {
		defer w.Close()
		_, _ = w.Write(meta)
		_, _ = w.Write([]byte(strings.Repeat("a", 64<<10)))
		select {
		case <-start:
		case <-ctx.Done():
			return
		}
		_, _ = w.Write([]byte(strings.Repeat("b", 192<<10)))
	})
	req, _ := http.NewRequestWithContext(ctx, "POST", controller.URL, r)
	req.ContentLength = int64(len(meta)) + (256 << 10)
	req.Header.Set("X-Cch-Metadata-Bytes", strconv.Itoa(len(meta)))
	res, err := controller.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	wg.Wait()
	if err != nil || string(data) != "done" {
		t.Fatal(err, string(data))
	}
}

func TestUploadCloseDropsBodyAndLease(t *testing.T) {
	for range 64 {
		releases := 0
		u := &upload{reader: bytes.NewReader(make([]byte, maxProjectionBytes)), release: func() { releases++ }}
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = io.Copy(io.Discard, u) })
		wg.Go(func() { _ = u.Close() })
		wg.Go(func() { _ = u.Close() })
		wg.Wait()
		if u.reader != nil || u.release != nil || releases != 1 {
			t.Fatalf("retained reader=%v, callback=%v, releases=%d", u.reader != nil, u.release != nil, releases)
		}
		if n, err := u.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Fatalf("read after close: %d, %v", n, err)
		}
	}
}

func TestHeadControlResponse(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "12")
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	w := httptest.NewRecorder()
	g := &gateway{upstream: newTransportPool()}
	g.forward(w, wireRequest(t, attempt{URL: up.URL, Method: http.MethodHead}, ""))
	if w.Code != 200 || w.Header().Get("Content-Length") != "" || w.Body.Len() != 0 {
		t.Fatal(w)
	}
}
