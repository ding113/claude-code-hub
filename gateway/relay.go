package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ding113/claude-code-hub/gateway/internal/ingress"
	"github.com/ding113/claude-code-hub/gateway/internal/stream"
)

const (
	streamHeader         = "X-Cch-Routing-Stream"
	streamCodingHeader   = "X-Cch-Routing-Encoding"
	upstreamCodingHeader = "X-Cch-Routing-Upstream-Encoding"
	auditTrailer         = "X-Cch-Routing-Audit"
)

// Only the serial native SSE path can hand off its response. Until the
// policy gate commits, every read is demand-driven and a failed attempt can
// be discarded without sending headers or bytes to the public connection.
type streamOptions struct {
	Owner         string         `json:"owner"`
	IdleTimeoutMS int            `json:"idleTimeoutMs"`
	Format        string         `json:"format"`
	Fixer         *stream.Config `json:"fixer"`
}
type streamRelay struct {
	owner   string
	control *streamOwner
	next    chan chan readResult
	ready   chan *io.PipeWriter
	coding  string // 仅 attach 写入，通过 ready 同步给直发协程。
	level   int
	done    chan struct{}
	encoded http.Header // 只属于原始压缩字节的校验头。
}
type readResult struct {
	data []byte
	err  error
}
type relays struct {
	owners  sync.Map // public request ID -> *streamOwner
	pending sync.Map // stream ID -> *streamRelay
}

type streamOwner struct {
	marker       io.ReadCloser // set by ModifyResponse on the public handler goroutine
	providerIdle atomic.Bool
}

// Node sees real disconnects immediately, but a successful public EOF must
// not look like an abort while Node reads the last usage frame from /forward.
// Release the private response independently, without delaying client EOF.
func (rs *relays) proxy(w http.ResponseWriter, r *http.Request, next http.Handler, timeout time.Duration) {
	id := r.Header.Get(bodyHeader)
	owner := &streamOwner{}
	rs.owners.Store(id, owner)
	defer rs.owners.Delete(id)

	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	stop := context.AfterFunc(r.Context(), cancel)
	complete := false
	defer func() {
		connected := stop()
		// A provider timeout also truncates the public pipe. Let Node see
		// the /forward trailer before closing its control response, or
		// that close could be mistaken for a client disconnect.
		if (!complete && !owner.providerIdle.Load()) || !connected || owner.marker == nil {
			cancel()
			if owner.marker != nil {
				_ = owner.marker.Close()
			}
			return
		}
		go func() {
			defer cancel()
			defer owner.marker.Close()
			// A hung worker must not pin this private socket after delivery.
			if timeout <= 0 {
				timeout = time.Minute
			}
			timer := time.AfterFunc(timeout, cancel)
			defer timer.Stop()
			_, _ = io.Copy(io.Discard, owner.marker)
		}()
	}()
	next.ServeHTTP(w, r.WithContext(ctx))
	complete = true
}

func (rs *relays) read(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		http.Error(w, "invalid stream", 400)
		return
	}
	raw, ok := rs.pending.Load(in.ID)
	if !ok {
		http.Error(w, "expired stream", 404)
		return
	}
	relay := raw.(*streamRelay)
	result := make(chan readResult, 1)
	select {
	case relay.next <- result:
	case <-relay.done:
		http.Error(w, "closed stream", 410)
		return
	case <-r.Context().Done():
		return
	}
	select {
	case chunk := <-result:
		switch {
		case len(chunk.data) > 0:
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(chunk.data)
		case chunk.err == io.EOF:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(chunk.err, ingress.ErrStorage):
			http.Error(w, "local storage exhausted", http.StatusTooManyRequests)
		default:
			http.Error(w, "upstream stream failed", 502)
		}
	case <-relay.done:
		http.Error(w, "closed stream", 410)
	case <-r.Context().Done():
	}
}

// Node accepted the prefix but the client may have left before its response
// headers reached attach. Claim the stream exactly once, even if the public
// response arrives concurrently. A nil writer leaves only the meter.
func (rs *relays) detach(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.ID == "" {
		http.Error(w, "invalid stream", http.StatusBadRequest)
		return
	}
	if raw, ok := rs.pending.LoadAndDelete(in.ID); ok {
		relay := raw.(*streamRelay)
		select {
		case relay.ready <- nil:
		case <-relay.done:
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// Keep the control response alive for its abort signal and the existing
// accounting task. Its one-byte start marker never reaches the client.
func (rs *relays) attach(resp *http.Response) error {
	id := resp.Header.Get(streamHeader)
	coding, level := parseEncoding(resp.Header.Get(streamCodingHeader))
	stripControlHeaders(resp.Header)
	if id == "" {
		return nil
	}
	raw, ok := rs.pending.Load(id)
	if !ok || raw.(*streamRelay).owner != resp.Request.Header.Get(bodyHeader) || !rs.pending.CompareAndDelete(id, raw) {
		return errors.New("invalid response handoff")
	}
	relay := raw.(*streamRelay)
	reader, writer := io.Pipe()
	if supportedCoding(coding) {
		relay.coding, relay.level = coding, level
	}
	// Once claimed, even a canceled response must deliver the writer.
	// The proxy closes the reader when the public connection goes away.
	select {
	case relay.ready <- writer:
	case <-relay.done:
		return errors.New("upstream stream closed")
	}
	relay.control.marker = resp.Body
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Del("Content-Encoding")
	if relay.coding != "" {
		resp.Header.Set("Content-Encoding", coding)
		for name, values := range relay.encoded {
			resp.Header[name] = values
		}
	}
	return nil
}

// Both signals and the underlying HTTP connection remain owned by /forward.
// Gate prefix bytes are retained once until the handoff. After commitment,
// both consumers are read and written in order, with backpressure at each.
func (g *gateway) serveStream(ctx context.Context, cancel context.CancelFunc, w http.ResponseWriter, resp *http.Response, options *streamOptions, coding string) error {
	rs := &g.streams
	timeout := g.upstream.bodyTimeout
	raw, present := rs.owners.Load(options.Owner)
	if !present {
		return context.Canceled
	}
	owner := raw.(*streamOwner)
	// Only the worker knows whether the gate accepted the last read. It
	// cancels /forward before commitment and starts metering afterwards.
	id := rand.Text()
	relay := &streamRelay{owner: options.Owner, control: owner, next: make(chan chan readResult), ready: make(chan *io.PipeWriter), done: make(chan struct{})}
	// 控制连接和回放使用解压后的正文，不能沿用压缩实体的摘要和 ETag。
	if coding != "" {
		if w.Header().Get(streamCodingHeader) != "" {
			relay.encoded = make(http.Header)
		}
		for _, name := range []string{"Content-MD5", "Content-Digest", "Repr-Digest", "Digest", "ETag"} {
			if values := w.Header().Values(name); relay.encoded != nil && len(values) > 0 {
				relay.encoded[http.CanonicalHeaderKey(name)] = values
			}
			w.Header().Del(name)
		}
	}
	rs.pending.Store(id, relay)
	defer rs.pending.Delete(id)
	defer close(relay.done)
	w.Header().Del("Content-Length")
	w.Header().Set(streamHeader, id)
	w.Header().Set("Trailer", auditTrailer+", "+transportError)
	w.WriteHeader(resp.StatusCode)
	w = &deadlineResponseWriter{ResponseWriter: w, timeout: timeout}
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil {
		return err
	}
	buf := streamBuffers.Get()
	defer streamBuffers.Put(buf)
	var deadline *time.Timer
	var expires time.Time
	var readErr error
	seenBytes := false
	readTimeout, onTimeout := timeout, cancel
	var source io.Reader = resp.Body
	var wire *encodedStream
	if relay.encoded != nil {
		wire = &encodedStream{Reader: source, pending: g.storage.NewPrefix(), chunkSize: len(buf)}
		defer wire.pending.Close()
		source = wire
	}
	var decoder io.ReadCloser
	defer func() {
		if decoder != nil {
			_ = decoder.Close()
		}
	}()
	// Only time the actual upstream read. Prefix replay, stream repair
	// and both downstream writes can block independently of the provider.
	read := func() []byte {
		if readErr != nil {
			return nil
		}
		if readTimeout > 0 {
			if wire != nil {
				expires = time.Now().Add(readTimeout)
			}
			if deadline == nil {
				deadline = time.AfterFunc(readTimeout, onTimeout)
			} else {
				deadline.Reset(readTimeout)
			}
			defer deadline.Stop()
		}
		if coding != "" && decoder == nil {
			decoder, readErr = decodeStream(source, coding)
			if readErr != nil {
				return nil
			}
			source = decoder
		}
		for {
			var n int
			n, readErr = source.Read(buf)
			if n != 0 || readErr != nil {
				seenBytes = seenBytes || n > 0
				return buf[:n]
			}
		}
	}
	prefix := g.storage.NewPrefix()
	defer prefix.Close()
	var client *io.PipeWriter
	// The timeout is for an abandoned control decision, never a slow upstream
	// read. Actual provider timeouts are still enforced by the policy layer.
	idle := time.NewTimer(time.Minute)
	defer idle.Stop()
gate:
	for {
		select {
		case result := <-relay.next:
			idle.Stop()
			chunk := read()
			if len(chunk) > 0 {
				var err error
				chunk, err = prefix.Append(chunk)
				if err != nil {
					// As for an upstream read error, let /read send the
					// failure before the worker cancels /forward.
					readErr = err
					prefix.Close()
				}
			}
			result <- readResult{chunk, readErr}
			idle.Reset(time.Minute)
		case client = <-relay.ready:
			break gate
		case <-idle.C:
			return errors.New("stream handoff expired")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	idle.Stop()
	attached := client != nil
	var encoder streamEncoder
	if attached {
		defer client.CloseWithError(io.ErrUnexpectedEOF)
		// A policy cancellation must also wake a pipe blocked on a client write.
		stop := context.AfterFunc(ctx, func() { _ = client.CloseWithError(ctx.Err()) })
		defer stop()
		if wire == nil && relay.coding != "" {
			var err error
			encoder, err = newEncoder(client, relay.coding, relay.level)
			if err != nil {
				return err
			}
			// 中途断流也要释放压缩上下文。先关闭管道，避免补写末帧或等待慢客户端。
			defer func() {
				if encoder != nil {
					_ = client.CloseWithError(io.ErrUnexpectedEOF)
					_ = encoder.Close()
				}
			}()
		}
	}
	config := options.Fixer
	if wire != nil {
		// 回放和计费读取原始事件，避免回放的数据与直发内容不同。
		config = nil
	}
	fixer := stream.New(config, options.Format)
	send := func(p []byte) error {
		if attached {
			// 仅压缩客户端分支，首包检查、修复、计费和重放始终使用明文。
			var err error
			if encoder == nil {
				_, err = client.Write(p)
			} else if _, err = encoder.Write(p); err == nil {
				err = encoder.Flush()
			}
			if err != nil {
				_ = client.CloseWithError(err)
				if encoder != nil {
					_ = encoder.Close()
					encoder = nil
				}
				attached = false
			}
		}
		return nil
	}
	emit := func(p []byte) error {
		if wire == nil {
			_ = send(p)
		}
		_, err := w.Write(p)
		return err
	}
	if err := prefix.Replay(buf, func(chunk []byte) error {
		return fixer.Push(chunk, false, emit)
	}); err != nil {
		return err
	}
	if wire != nil {
		if err := wire.pending.Replay(buf, send); err != nil {
			return err
		}
		wire.send = func(p []byte) {
			if !attached {
				return
			}
			// 原始字节由解码器读取时直发。慢客户端写入不计入上游读取超时。
			if deadline != nil && deadline.Stop() {
				// 一次解码可能多次读取压缩块，保留已消耗的读取时间。
				remaining := time.Until(expires)
				defer func() {
					expires = time.Now().Add(remaining)
					deadline.Reset(remaining)
				}()
			}
			_ = send(p)
		}
	}
	if err := rc.Flush(); err != nil {
		return err
	}
	// Node owns the gate and first-byte timeout. After the first byte,
	// switch once to the provider idle limit if it is the earlier deadline.
	providerIdle := time.Duration(options.IdleTimeoutMS) * time.Millisecond
	useProviderIdle := providerIdle > 0 && (timeout <= 0 || providerIdle <= timeout)
	for readErr == nil {
		if useProviderIdle && seenBytes {
			useProviderIdle = false
			deadline = nil // the old timer was stopped when the previous read returned
			readTimeout = providerIdle
			onTimeout = func() {
				owner.providerIdle.Store(true)
				cancel()
			}
		}
		chunk := read()
		if err := fixer.Push(chunk, false, emit); err != nil {
			return err
		}
		if err := rc.Flush(); err != nil {
			return err
		}
	}
	if owner.providerIdle.Load() {
		// The public pipe must fail, but let the private HTTP response
		// finish so its trailer distinguishes idle from transport errors.
		w.Header().Set(transportError, "streaming_idle")
		return nil
	}
	if readErr != io.EOF {
		return readErr
	}
	if err := fixer.Push(nil, true, emit); err != nil {
		return err
	}
	if audit := fixer.Audit(); audit != nil {
		jsonAudit, _ := json.Marshal(audit)
		w.Header().Set(auditTrailer, string(jsonAudit))
	}
	if attached {
		if encoder != nil {
			// 末帧失败只终止客户端连接，不能丢掉已经收到的用量。
			err := encoder.Close()
			encoder = nil
			return client.CloseWithError(err)
		}
		return client.Close()
	}
	return nil
}
