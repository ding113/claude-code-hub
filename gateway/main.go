package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ding113/claude-code-hub/gateway/internal/ingress"
)

const bodyHeader = "X-Cch-Routing-Body"

type gateway struct {
	storage  *ingress.Storage
	bodies   bodyRegistry
	streams  relays
	upstream *transportPool
	node     *httputil.ReverseProxy
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("routing gateway stopped", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	return supervise(ctx, args)
}

func publicServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
		// Preserve Node's requestTimeout. Reading the entire request must be
		// bounded even before policy runs. Streaming responses can last longer.
		ReadTimeout: 5 * time.Minute,
		IdleTimeout: 120 * time.Second,
	}
}

// Node uses positive shutdown deadlines. A blank or zero setting keeps
// the default even though a zero fetch timeout disables that timer.
func shutdownTimeout() time.Duration {
	const workerDefault = 28 * time.Second
	worker := timeoutFromEnv("SHUTDOWN_HARD_EXIT_MS", workerDefault)
	if worker <= 0 {
		worker = workerDefault
	}
	clusterDefault := worker + 5*time.Second
	cluster := timeoutFromEnv("CCH_MULTICORE_SHUTDOWN_TIMEOUT_MS", clusterDefault)
	if cluster <= 0 {
		cluster = clusterDefault
	}
	return max(cluster, worker) + 2*time.Second
}

func supervise(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: cch-gateway node [options] cluster.js")
	}
	dir, err := os.MkdirTemp("", "cch-routing-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	controlPath := filepath.Join(dir, "core")
	nodePath := filepath.Join(dir, "node")
	listener, err := net.Listen("unix", controlPath)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(controlPath, 0600); err != nil {
		return err
	}

	host := os.Getenv("HOSTNAME")
	if host == "" || host == "*" {
		host = "0.0.0.0"
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "3000"
		if os.Getenv("NODE_ENV") != "production" {
			port = "13500"
		}
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return errors.New("invalid PORT")
	}
	public, err := net.Listen("tcp", net.JoinHostPort(strings.Trim(host, "[]"), port))
	if err != nil {
		return err
	}
	defer public.Close()

	g := &gateway{
		storage:  &ingress.Storage{Limits: ingress.FromEnv()},
		node:     nodeProxy(nodePath),
		upstream: newTransportPool(),
	}
	g.node.ModifyResponse = g.attach
	rpc := http.NewServeMux()
	rpc.HandleFunc("POST /read", g.streams.read)
	rpc.HandleFunc("POST /detach", g.streams.detach)
	rpc.HandleFunc("POST /rank", rank)
	rpc.HandleFunc("POST /spill", g.storage.ReserveSpill)
	rpc.HandleFunc("POST /inspect", g.inspect)
	rpc.HandleFunc("POST /body", g.readBody)
	rpc.HandleFunc("POST /hash", g.hashBody)
	rpc.HandleFunc("POST /forward", g.forward)
	control := &http.Server{Handler: rpc, ReadHeaderTimeout: 10 * time.Second}
	server := publicServer(g)
	errorsCh := make(chan error, 2)
	go func() { errorsCh <- control.Serve(listener) }()

	// This directory is mode 0700. The Node listener never binds the
	// public port, and only the gateway can attach a body reference to it.
	node := exec.Command(args[0], args[1:]...)
	node.Env = append(os.Environ(),
		"CCH_ROUTING_SOCKET="+controlPath,
		"CCH_CONTROL_SOCKET="+nodePath,
		"CCH_MEMORY_SPILL_DIR="+g.storage.Directory,
	)
	node.Stdout, node.Stderr = os.Stdout, os.Stderr
	if err := node.Start(); err != nil {
		return err
	}
	nodeExit := make(chan error, 1)
	go func() { nodeExit <- node.Wait() }()
	go func() { errorsCh <- server.Serve(public) }()
	slog.Info("routing gateway listening", "address", public.Addr(), "strategy", "manual")
	var result error
	select {
	case <-ctx.Done():
	case err := <-nodeExit:
		_ = server.Close()
		_ = control.Close()
		return fmt.Errorf("control process exited unexpectedly: %v", err)
	case err := <-errorsCh:
		result = err
	}

	// Stop admission first. Give Node its configured shutdown budget to
	// drain in-flight requests and flush terminal writes. The private RPC
	// listener must remain available to those requests throughout.
	drainContext, cancel := context.WithTimeout(context.Background(), time.Second)
	_ = server.Shutdown(drainContext)
	cancel()
	_ = node.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(shutdownTimeout())
	defer timer.Stop()
	select {
	case err := <-nodeExit:
		if result == nil {
			result = err
		}
	case <-timer.C:
		_ = node.Process.Kill()
		<-nodeExit
		result = errors.New("control process exceeded shutdown deadline")
	}
	// A final buffered chunk may still be on the way to a slow client.
	flushContext, finish := context.WithTimeout(context.Background(), time.Second)
	_ = server.Shutdown(flushContext)
	finish()
	_ = server.Close()
	_ = control.Close()
	return result
}

// A read timeout also cancels the incoming context. The reverse proxy's
// transport may report only that cancellation, so keep the read result.
type forwardedUpload struct {
	io.ReadCloser
	timedOut atomic.Bool
}

func (b *forwardedUpload) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		b.timedOut.Store(true)
	}
	return n, err
}

func uploadTimeout(w http.ResponseWriter) {
	w.Header().Set("Connection", "close")
	proxyError(w, http.StatusRequestTimeout, "Request body timed out")
}

func nodeProxy(socket string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host = "http", "cch-control"
			p.Out.Host = p.In.Host
			// Reinstall only the reference created by ServeHTTP. The reverse
			// proxy removes fields named by a client Connection header.
			if id := p.In.Header.Get(bodyHeader); id != "" {
				p.Out.Header.Set(bodyHeader, id)
			}
			// The IP extraction policy trusts configured incoming headers.
			// Preserve these rather than appending a container network hop.
			for _, key := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if vals := p.In.Header.Values(key); len(vals) > 0 {
					p.Out.Header[key] = vals
				}
			}
			p.Out.URL.RawQuery = p.In.URL.RawQuery
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
			},
			DisableCompression: true, MaxIdleConns: 1024, MaxIdleConnsPerHost: 1024,
			IdleConnTimeout: 4 * time.Second,
		},
		FlushInterval: -1,
		BufferPool:    &streamBuffers,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if body, ok := r.Body.(*forwardedUpload); ok && body.timedOut.Load() {
				uploadTimeout(w)
				return
			}
			if r.Context().Err() != nil {
				return
			}
			proxyError(w, http.StatusServiceUnavailable, "Gateway is starting or unavailable")
		},
	}
}

type copyBuffers struct {
	pool sync.Pool
	size int
}

func (p *copyBuffers) Get() []byte {
	if b := p.pool.Get(); b != nil {
		return b.([]byte)
	}
	return make([]byte, p.size)
}
func (p *copyBuffers) Put(b []byte) { p.pool.Put(b) }

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	writeTimeout := 10 * time.Minute
	if g.upstream != nil {
		writeTimeout = g.upstream.bodyTimeout
	}
	w = &deadlineResponseWriter{ResponseWriter: w, timeout: writeTimeout}
	stripControlHeaders(r.Header)
	if !canProject(r) {
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = &forwardedUpload{ReadCloser: r.Body}
		}
		g.node.ServeHTTP(w, r)
		return
	}

	stored, wireSize, err := g.storage.Load(r)
	if err != nil {
		// net/http cancels the request context on a read deadline as well
		// as on disconnect. Avoid an implicit 200 on a timed-out upload.
		if errors.Is(err, os.ErrDeadlineExceeded) {
			uploadTimeout(w)
			return
		}
		if r.Context().Err() != nil {
			return
		}
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, ingress.ErrSize):
			status = http.StatusRequestEntityTooLarge
		case errors.Is(err, ingress.ErrStorage):
			status = http.StatusTooManyRequests
		}
		proxyError(w, status, err.Error())
		return
	}
	indexBytes, ok := scanBudget(stored.Raw)
	if !ok {
		stored.Close()
		proxyError(w, http.StatusBadRequest, "JSON nesting limit exceeded")
		return
	}
	r.TransferEncoding = nil
	r.Header.Del("Content-Length")
	r.Header.Del("Content-Encoding")
	if len(stored.Raw) <= maxProjectionBytes {
		// Small requests always need their exact payload for policy and
		// snapshots. Send it with the request, saving two private round trips.
		r.Header.Set(bodyHeader, "inline-"+rand.Text())
		r.ContentLength = int64(len(stored.Raw))
		if len(stored.Raw) == 0 {
			stored.Close()
			r.Body = http.NoBody
		} else {
			r.Body = &upload{reader: bytes.NewReader(stored.Raw), release: stored.Close}
		}
	} else {
		if !stored.ReserveIndex(indexBytes) {
			stored.Close()
			proxyError(w, http.StatusTooManyRequests, ingress.ErrStorage.Error())
			return
		}
		entry := g.bodies.add(stored, wireSize)
		defer g.bodies.remove(entry.id)
		r.Header.Set(bodyHeader, entry.id)
		r.Body = http.NoBody
		r.ContentLength = 0
	}
	g.streams.proxy(w, r, g.node, writeTimeout)
}

func (g *gateway) attach(resp *http.Response) error {
	parked := resp.Header.Get(streamHeader) != ""
	if err := g.streams.attach(resp); err != nil {
		return err
	}
	if parked {
		// No retries remain after the direct stream commits. Outstanding
		// uploads have their own reference and can finish independently.
		g.bodies.remove(resp.Request.Header.Get(bodyHeader))
	}
	return nil
}

func canProject(r *http.Request) bool {
	if r.Method != http.MethodPost || r.Body == nil || r.Body == http.NoBody {
		return false
	}
	path := strings.ToLower(strings.TrimSuffix(r.URL.Path, "/"))
	switch path {
	case "/v1/messages", "/v1/messages/count_tokens", "/v1/responses", "/v1/responses/compact", "/v1/chat/completions", "/v1/embeddings":
	default:
		if !strings.HasPrefix(path, "/v1beta/models/") || !strings.Contains(path, ":") {
			return false
		}
	}
	media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if media != "" && !strings.EqualFold(strings.TrimSpace(media), "application/json") && !strings.HasSuffix(strings.ToLower(media), "+json") {
		return false
	}
	for part := range strings.SplitSeq(strings.ToLower(strings.Join(r.Header.Values("Content-Encoding"), ",")), ",") {
		switch strings.TrimSpace(part) {
		case "", "identity", "gzip", "x-gzip", "deflate", "br", "zstd":
		default:
			return false
		}
	}
	return true
}

// HTTP URLs come only from the private policy channel after CCH selected
// an administrator-configured provider. Disable redirects on this channel.
func parseUpstream(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, errors.New("invalid upstream URL")
	}
	return u, nil
}

// Both the public response and a parked upstream hold their buffers for
// the life of a stream. Most SSE frames are well under 4 KiB.
var streamBuffers = copyBuffers{size: 4 << 10}
var responseBuffers = copyBuffers{size: 32 << 10}

// ReverseProxy copies response bytes synchronously to its response writer.
// Refresh a write deadline per copy so an idle stream can remain open while
// a client that stops reading cannot pin the handler indefinitely.
type deadlineResponseWriter struct {
	http.ResponseWriter
	timeout time.Duration
}

func (w *deadlineResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *deadlineResponseWriter) Write(p []byte) (int, error) {
	controller := http.NewResponseController(w.ResponseWriter)
	if w.timeout > 0 {
		_ = controller.SetWriteDeadline(time.Now().Add(w.timeout))
	}
	n, err := w.ResponseWriter.Write(p)
	if w.timeout > 0 {
		_ = controller.SetWriteDeadline(time.Time{})
	}
	return n, err
}

func (w *deadlineResponseWriter) FlushError() error {
	controller := http.NewResponseController(w.ResponseWriter)
	if w.timeout > 0 {
		_ = controller.SetWriteDeadline(time.Now().Add(w.timeout))
	}
	err := controller.Flush()
	if w.timeout > 0 {
		_ = controller.SetWriteDeadline(time.Time{})
	}
	return err
}
