package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http2"

	"github.com/ding113/claude-code-hub/gateway/internal/identity"
)

const transportError = "X-Cch-Routing-Transport-Error"

func proxyError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	kind := "api_error"
	switch status {
	case http.StatusBadRequest:
		kind = "invalid_request_error"
	case http.StatusServiceUnavailable:
		kind = "service_unavailable_error"
	case http.StatusTooManyRequests:
		kind = "rate_limit_error"
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": message, "type": kind, "code": kind}})
}

type transportPool struct {
	http1, http2 *http.Transport
	bodyTimeout  time.Duration
}

func timeoutFromEnv(key string, fallback time.Duration) time.Duration {
	raw, set := os.LookupEnv(key)
	if !set {
		return fallback
	}
	// Match numeric environment values accepted by Node's Number(), e.g.
	// scientific notation. An explicit zero disables the timeout.
	raw = strings.TrimFunc(raw, identity.IsTrimSpace)
	if raw == "" {
		return 0
	}
	if strings.Contains(raw, "_") {
		return fallback
	}
	ms, err := strconv.ParseFloat(raw, 64)
	if len(raw) > 2 && raw[0] == '0' && strings.ContainsRune("xXoObB", rune(raw[1])) {
		var n uint64
		n, err = strconv.ParseUint(raw, 0, 64)
		ms = float64(n)
	}
	if err != nil || math.IsNaN(ms) || ms < 0 || ms*float64(time.Millisecond) >= math.MaxInt64 {
		return fallback
	}
	return time.Duration(ms * float64(time.Millisecond))
}

func newTransportPool() *transportPool {
	connect := timeoutFromEnv("FETCH_CONNECT_TIMEOUT", 30*time.Second)
	transport := &http.Transport{
		DialContext:        (&net.Dialer{Timeout: connect, KeepAlive: 30 * time.Second}).DialContext,
		DisableCompression: true,
		MaxIdleConns:       1024, MaxIdleConnsPerHost: 128, IdleConnTimeout: 90 * time.Second,
		TLSHandshakeTimeout:   connect,
		ResponseHeaderTimeout: timeoutFromEnv("FETCH_HEADERS_TIMEOUT", 10*time.Minute),
		ExpectContinueTimeout: time.Second,
	}
	// Do not inherit a process-wide HTTP proxy. Providers with explicit
	// proxy configuration keep CCH's existing per-provider agent and fallback.
	h2 := transport.Clone()
	h2.ForceAttemptHTTP2 = true
	return &transportPool{transport, h2, timeoutFromEnv("FETCH_BODY_TIMEOUT", 10*time.Minute)}
}

type attempt struct {
	URL            string            `json:"url"`
	Method         string            `json:"method"`
	Headers        map[string]string `json:"headers"`
	UploadEncoding string            `json:"uploadEncoding"`
	HTTP2          bool              `json:"http2"`
	Body           *bodyReference    `json:"body"`
	Raw            bool              `json:"raw"`
	Stream         *streamOptions    `json:"stream"`
}

// RoundTrip is allowed to finish before the last upload read. The transport's
// Close owns the reference, including early returns and client cancellation.
type upload struct {
	reader  io.Reader
	mu      sync.Mutex
	release func()
}

// Both inline and mapped uploads are memory readers. The reverse proxy can
// retain a closed request throughout a long stream, so drop both references
// under the same lock as Read before giving the bytes back to the budget.
func (u *upload) Read(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.reader == nil {
		return 0, io.EOF
	}
	return u.reader.Read(p)
}

func (u *upload) Close() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.reader != nil {
		u.reader = nil
		u.release()
		u.release = nil
	}
	return nil
}

func (g *gateway) prepare(r *http.Request, a *attempt) (*http.Request, *http.Transport, error) {
	// Wire format = fixed-length metadata followed by optional request
	// bytes. The latter flow directly to upstream on compatibility calls.
	size, err := strconv.ParseInt(r.Header.Get("X-Cch-Metadata-Bytes"), 10, 64)
	if err != nil || size <= 0 || size > r.ContentLength {
		return nil, nil, errors.New("invalid metadata size")
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, size)).Decode(a); err != nil {
		return nil, nil, err
	}
	target, err := parseUpstream(a.URL)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(r.Context(), a.Method, target.String(), nil)
	if err != nil {
		return nil, nil, err
	}
	for key, value := range a.Headers {
		req.Header.Set(key, value)
	}
	stripTransportHeaders(req.Header)
	req.Header.Del("Content-Length")
	req.Header.Del("Host")
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header["User-Agent"] = []string{""}
	}
	switch {
	case a.Body != nil:
		entry := g.bodies.acquire(a.Body.ID)
		if entry == nil {
			return nil, nil, errors.New("request body released")
		}
		reader, length, err := a.Body.compose(entry, a.Raw)
		if err != nil {
			g.bodies.release(entry)
			return nil, nil, err
		}
		req.Body = &upload{reader: reader, release: func() { g.bodies.release(entry) }}
		req.ContentLength = length
	case r.ContentLength > size:
		req.ContentLength = r.ContentLength - size
		// The transport checks for extra bytes after writing ContentLength.
		// A quick upstream can already be sending a response then. Do not
		// perform that last read against a closed control request.
		req.Body = io.NopCloser(io.LimitReader(r.Body, req.ContentLength))
	}
	if a.UploadEncoding != "" && req.Body != nil && !a.Raw {
		if err := encodeUpload(req, a.UploadEncoding); err != nil {
			return nil, nil, err
		}
	}
	t := g.upstream.http1
	if a.HTTP2 {
		t = g.upstream.http2
	}
	return req, t, nil
}

func stripTransportHeaders(h http.Header) {
	for _, connection := range h.Values("Connection") {
		for field := range strings.SplitSeq(connection, ",") {
			h.Del(strings.TrimSpace(field))
		}
	}
	stripControlHeaders(h)
	for _, field := range []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(field)
	}
}

func stripControlHeaders(h http.Header) {
	for _, field := range []string{bodyHeader, transportError, streamHeader, streamCodingHeader, auditTrailer, "X-Cch-Metadata-Bytes", "X-Cch-Internal-Secret", "X-Cch-Responses-Ws-Forward", "X-Cch-Responses-Ws-Session", "X-Cch-Client-Transport"} {
		h.Del(field)
	}
}

func (g *gateway) forward(w http.ResponseWriter, r *http.Request) {
	var a attempt
	req, transport, err := g.prepare(r, &a)
	if err != nil {
		w.Header().Set(transportError, "invalid_request")
		http.Error(w, "invalid upstream attempt", 400)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// Do not let the server drain an unfinished upload on the first
	// response flush. The transport is still the only reader of r.Body.
	if req.Body != nil && a.Body == nil {
		_ = http.NewResponseController(w).EnableFullDuplex()
	}
	// RoundTrip performs one attempt. Redirects and provider-level retries
	// belong to the policy pipeline and must never occur implicitly here.
	resp, err := transport.RoundTrip(req.WithContext(ctx))
	if err != nil {
		code := "UND_ERR_SOCKET"
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			code = "UND_ERR_HEADERS_TIMEOUT"
		}
		// A reset before headers is a StreamError. It lacks the "http2:"
		// prefix of connection-level errors. Both allow Node to retry the
		// same provider with HTTP/1.1 under the existing policy.
		var reset http2.StreamError
		if a.HTTP2 && (errors.As(err, &reset) || strings.Contains(err.Error(), "http2:")) {
			code = "ERR_HTTP2_ERROR"
		}
		w.Header().Set(transportError, code)
		http.Error(w, "upstream transport error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	stripTransportHeaders(resp.Header)
	for key, values := range resp.Header {
		w.Header()[key] = values
	}
	if req.Method == http.MethodHead {
		// The control request is a POST with no response payload.
		w.Header().Del("Content-Length")
		w.WriteHeader(resp.StatusCode)
		return
	}
	coding, decodable := streamCoding(resp.Header)
	mediaType, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	if a.Stream != nil && a.Stream.Owner != "" && resp.StatusCode == http.StatusOK && decodable && strings.EqualFold(strings.TrimSpace(mediaType), "text/event-stream") {
		w.Header().Del("Content-Encoding")
		if coding != "" {
			if noTransform(resp.Header) {
				// 控制连接读取明文，原始编码仅用于客户端直发。
				w.Header().Set(streamCodingHeader, strings.TrimPrefix(coding, "x-"))
			} else {
				for _, field := range []string{"Content-MD5", "Content-Digest", "Repr-Digest", "Digest", "ETag"} {
					w.Header().Del(field)
				}
			}
		}
		if err := g.serveStream(ctx, cancel, w, resp, a.Stream, coding); err != nil {
			panic(http.ErrAbortHandler)
		}
		return
	}
	w.WriteHeader(resp.StatusCode)
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil {
		return
	}
	buf := responseBuffers.Get()
	defer responseBuffers.Put(buf)
	var deadline *time.Timer
	if g.upstream.bodyTimeout > 0 {
		deadline = time.AfterFunc(g.upstream.bodyTimeout, cancel)
		defer deadline.Stop()
	}
	for {
		n, err := resp.Body.Read(buf)
		if deadline != nil {
			deadline.Stop()
		}
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			// Do not turn a truncated stream into a successful EOF on the
			// control connection. Node finalizes the partial usage.
			panic(http.ErrAbortHandler)
		}
		if deadline != nil {
			deadline.Reset(g.upstream.bodyTimeout)
		}
	}
}
