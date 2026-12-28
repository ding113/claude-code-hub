package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/gateway/internal/ingress"
	"github.com/ding113/claude-code-hub/gateway/internal/stream"
)

func TestStreamMarkerLifetime(t *testing.T) {
	for _, mode := range []string{"delayed", "timeout", "disconnect", "provider idle"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			path := testSocket(t)
			socket, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			var streams relays
			marker := make(chan struct{})
			closed := make(chan error, 1)
			worker := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(streamHeader, "stream")
				_, _ = w.Write([]byte{1})
				w.(http.Flusher).Flush()
				select {
				case <-marker:
					closed <- nil
				case <-r.Context().Done():
					closed <- r.Context().Err()
				case <-ctx.Done():
				}
			})}
			go worker.Serve(socket)
			defer worker.Close()
			proxy := nodeProxy(path)
			proxy.ModifyResponse = streams.attach
			timeout := 3 * time.Second
			if mode == "timeout" {
				timeout = 100 * time.Millisecond
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set(bodyHeader, "owner")
				streams.proxy(w, r, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					owner, _ := streams.owners.Load("owner")
					relay := &streamRelay{owner: "owner", control: owner.(*streamOwner), ready: make(chan *io.PipeWriter)}
					streams.pending.Store("stream", relay)
					go func() {
						select {
						case pipe := <-relay.ready:
							_, _ = io.WriteString(pipe, "result")
							if mode == "provider idle" {
								relay.control.providerIdle.Store(true)
								_ = pipe.CloseWithError(io.ErrUnexpectedEOF)
								return
							}
							if mode == "disconnect" {
								<-r.Context().Done()
							}
							_ = pipe.Close()
						case <-ctx.Done():
						}
					}()
					proxy.ServeHTTP(w, r)
				}), timeout)
			}))
			defer server.Close()
			req, _ := http.NewRequestWithContext(ctx, "GET", server.URL, nil)
			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if mode == "disconnect" {
				_ = res.Body.Close()
			} else {
				data, err := io.ReadAll(res.Body)
				if (err != nil) != (mode == "provider idle") || string(data) != "result" {
					t.Fatalf("public result: %q %v", data, err)
				}
			}
			keepMarker := mode == "delayed" || mode == "provider idle"
			if keepMarker {
				select {
				case err := <-closed:
					t.Fatalf("worker canceled before sending marker EOF: %v", err)
				case <-time.After(30 * time.Millisecond):
					close(marker)
				}
			}
			select {
			case err := <-closed:
				if (err == nil) != keepMarker {
					t.Fatalf("worker ended with %v", err)
				}
			case <-ctx.Done():
				t.Fatal("worker still waiting")
			}
		})
	}
}

// POST /forward and the client's private control response are different
// connections. Keep both live to catch deadlocks at the commitment seam.
func TestStreamHandoff(t *testing.T) {
	for _, mode := range []string{
		"direct", "gate", "spill", "no space", "eof", "detached", "detach first", "upstream error",
		"rejected", "policy canceled", "slow policy", "abort reading", "slow client",
		"provider idle", "detached idle", "transport timeout", "slow first byte",
		"gzip", "zstd", "br", "to br", "preserve gzip", "preserve zstd", "preserve br",
	} {
		t.Run(mode, func(t *testing.T) {
			storage := &ingress.Storage{Limits: ingress.Limits{Directory: t.TempDir(), Spill: 8192, Prebuffer: 8192}}
			switch mode {
			case "spill", "detach first", "rejected", "policy canceled", "abort reading":
				storage.Prebuffer = 1
			case "no space":
				storage.Prebuffer, storage.Spill = 1, 1
			}
			g := &gateway{upstream: newTransportPool(), storage: storage}
			upCoding, downCoding := "", ""
			preserved := strings.TrimPrefix(mode, "preserve ")
			if preserved == mode {
				preserved = ""
			}
			var original, delivered bytes.Buffer
			switch mode {
			case "gzip":
				upCoding, downCoding = "gzip", "zstd"
			case "zstd":
				upCoding, downCoding = "zstd", "gzip"
			case "br":
				upCoding, downCoding = "br", "zstd"
			case "to br":
				upCoding, downCoding = "zstd", "br"
			case "preserve gzip", "preserve zstd", "preserve br":
				upCoding, downCoding = preserved, preserved
				storage.Prebuffer = 1
			}
			var idleMS int
			switch mode {
			case "slow client", "provider idle", "slow first byte":
				idleMS = 100
			case "detached idle":
				idleMS = 100
				g.upstream.bodyTimeout = 0
			case "transport timeout":
				idleMS = 1_000
				g.upstream.bodyTimeout = 100 * time.Millisecond
			}
			entry := storeFixture(t, g, `{"message":"`+strings.Repeat("x", maxProjectionBytes)+`"}`)
			const first = "\xef\xbb\xbfdata: first\n\n"
			last := "data: last\n\n"
			if mode == "slow policy" {
				last = strings.Repeat("data: 1234567\n\n", 1<<19)
			}
			sendTail := make(chan struct{})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			g.streams.owners.Store(entry.id, &streamOwner{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set(upstreamCodingHeader, "fake")
				var dst io.Writer = w
				var encoder streamEncoder
				if upCoding != "" {
					var err error
					if preserved != "" {
						w.Header().Set("Cache-Control", "private, No-Transform")
						dst = io.MultiWriter(&original, w)
					}
					encoder, err = newEncoder(dst, upCoding, 2)
					if err != nil {
						t.Error(err)
						return
					}
					defer encoder.Close()
					dst = encoder
					w.Header().Set("Content-Encoding", upCoding)
					w.Header().Set("ETag", "old")
					w.Header().Set("Content-Digest", "encoded")
					w.Header().Set(streamCodingHeader, "fake")
				}
				if mode == "slow first byte" {
					w.(http.Flusher).Flush()
					time.Sleep(2 * time.Duration(idleMS) * time.Millisecond)
				}
				_, _ = io.WriteString(dst, first)
				if encoder != nil {
					if err := encoder.Flush(); err != nil {
						t.Error(err)
					}
				}
				w.(http.Flusher).Flush()
				if mode == "eof" {
					return
				}
				select {
				case <-sendTail:
				case <-r.Context().Done():
					return
				case <-ctx.Done():
					return
				}
				if mode == "upstream error" {
					panic(http.ErrAbortHandler)
				}
				_, _ = io.WriteString(dst, last)
			}))
			defer upstream.Close()
			controller := httptest.NewServer(http.HandlerFunc(g.forward))
			defer controller.Close()
			r := wireRequest(t, attempt{
				URL: upstream.URL, Method: "POST", Body: &bodyReference{ID: entry.id},
				Headers: map[string]string{"Accept-Encoding": "zstd, br, gzip"},
				Stream: &streamOptions{
					Owner: entry.id, IdleTimeoutMS: idleMS, Format: "claude",
					Fixer: &stream.Config{FixEncoding: true, MaxFixSize: 1024},
				},
			}, "")
			req, _ := http.NewRequestWithContext(ctx, "POST", controller.URL, r.Body)
			req.Header = r.Header
			req.ContentLength = r.ContentLength
			obs, err := controller.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer obs.Body.Close()
			if obs.Header.Get(upstreamCodingHeader) != upCoding {
				t.Fatal(obs.Header)
			}
			if obs.Header.Get("Content-Encoding") != "" || obs.Header.Get("ETag") != "" || obs.Header.Get("Content-Digest") != "" || obs.Header.Get(streamCodingHeader) != preserved {
				t.Fatal(obs.Header)
			}
			id := obs.Header.Get(streamHeader)
			if id == "" {
				t.Fatal("no stream")
			}
			got, ok := g.streams.pending.Load(id)
			if !ok {
				t.Fatal("not parked")
			}
			relay := got.(*streamRelay)
			read := func(status int) string {
				return string(rpcTest(t, g.streams.read, bodyReference{ID: id}, status))
			}
			if mode == "no space" {
				read(429)
			} else if mode != "direct" && mode != "slow first byte" {
				var prefix strings.Builder
				for prefix.Len() < len(first) {
					chunk := read(200)
					if chunk == "" {
						t.Fatal("empty gate prefix")
					}
					prefix.WriteString(chunk)
				}
				if prefix.String() != first {
					t.Fatalf("gate prefix %q", prefix.String())
				}
			}
			if mode == "eof" {
				read(204)
			}
			if mode == "rejected" || mode == "abort reading" || mode == "no space" {
				if mode == "abort reading" {
					// The upstream stalled. Node rejects the pending gate read
					// on client abort and closes the observation connection.
					select {
					case relay.next <- make(chan readResult, 1):
					case <-ctx.Done():
						t.Fatal("prefix read did not start")
					}
				}
				obs.Body.Close()
				select {
				case <-relay.done:
				case <-ctx.Done():
					t.Fatal("rejected stream leaked")
				}
				return
			}
			response := func(owner string) *http.Response {
				control := httptest.NewRequest("POST", "/", nil).WithContext(ctx)
				control.Header.Set(bodyHeader, owner)
				h := http.Header{}
				h.Set(streamHeader, id)
				h.Set("Content-Length", "1")
				h.Set("Content-Encoding", "gzip")
				if downCoding != "" {
					h.Set(streamCodingHeader, downCoding+";level=2")
				}
				return &http.Response{Request: control, Header: h, ContentLength: 1, Body: io.NopCloser(strings.NewReader("1"))}
			}
			if g.attach(response("wrong")) == nil {
				t.Fatal("foreign response accepted")
			}
			res := response(entry.id)
			if mode == "detach first" {
				// The response headers haven't arrived. The client has
				// already left, so Node can drain without a public reader.
				rpcTest(t, g.streams.detach, bodyReference{}, http.StatusBadRequest)
				rpcTest(t, g.streams.detach, bodyReference{ID: id}, http.StatusNoContent)
				rpcTest(t, g.streams.detach, bodyReference{ID: id}, http.StatusNoContent)
				if g.attach(res) == nil {
					t.Fatal("delayed response claimed a detached stream")
				}
				close(sendTail)
				data, err := io.ReadAll(obs.Body)
				if err != nil || string(data) != strings.TrimPrefix(first, "\xef\xbb\xbf")+last {
					t.Fatalf("lost metering bytes after early detach: %q, %v", data, err)
				}
				return
			}
			if err := g.attach(res); err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if preserved != "" && (res.Header.Get("ETag") != "old" || res.Header.Get("Content-Digest") != "encoded") {
				t.Fatal(res.Header)
			}
			if g.attach(response(entry.id)) == nil || res.Header.Get(streamHeader) != "" || res.Header.Get(streamCodingHeader) != "" || res.Header.Get("Content-Length") != "" || res.Header.Get("Content-Encoding") != downCoding || res.ContentLength != -1 || g.bodies.acquire(entry.id) != nil {
				t.Fatal("handoff did not consume references")
			}
			read(404)
			if mode == "detached" || mode == "detached idle" {
				res.Body.Close()
				rpcTest(t, g.streams.detach, bodyReference{ID: id}, http.StatusNoContent)
			}
			if mode == "policy canceled" {
				// The client has not read the prefix. Policy cancellation must
				// release the upstream even when delivery to the client blocks.
				obs.Body.Close()
				select {
				case <-relay.done:
				case <-ctx.Done():
					t.Fatal("policy cancel failed to release stream")
				}
				return
			}
			var prefix []byte
			var public io.Reader = res.Body
			if downCoding != "" {
				// 上游仍在等待 sendTail，客户端应已能解出修复后的第一条事件。
				decoded, err := decodeStream(io.TeeReader(res.Body, &delivered), downCoding)
				if err != nil {
					t.Fatal(err)
				}
				defer decoded.Close()
				public = decoded
				prefix = make([]byte, len(strings.TrimPrefix(first, "\xef\xbb\xbf")))
				if _, err := io.ReadFull(public, prefix); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "provider idle" && mode != "detached idle" && mode != "transport timeout" {
				close(sendTail)
			}
			type observation struct {
				data []byte
				err  error
			}
			metered := make(chan observation, 1)
			go func() {
				if mode == "slow policy" {
					// Let the policy socket fill before draining it.
					time.Sleep(100 * time.Millisecond)
				}
				data, err := io.ReadAll(obs.Body)
				metered <- observation{data, err}
			}()
			if mode == "slow client" {
				// Consume the prefix, then block the next ordinary public write
				// for longer than the provider deadline before resuming.
				prefix = make([]byte, len(strings.TrimPrefix(first, "\xef\xbb\xbf")))
				if _, err := io.ReadFull(res.Body, prefix); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Duration(idleMS) * time.Millisecond)
			}
			client, clientErr := io.ReadAll(public)
			client = append(prefix, client...)
			result := <-metered
			observed, obsErr := result.data, result.err
			want := strings.TrimPrefix(first, "\xef\xbb\xbf")
			switch mode {
			case "provider idle", "detached idle":
				if clientErr == nil || obsErr != nil || string(observed) != want || obs.Trailer.Get(transportError) != "streaming_idle" {
					t.Fatalf("provider idle: client=%v metered=%q err=%v trailers=%v", clientErr, observed, obsErr, obs.Trailer)
				}
				return
			case "upstream error", "transport timeout":
				if clientErr == nil || obsErr == nil || string(client) != want || string(observed) != want {
					t.Fatalf("upstream error lost %q %q %v %v", client, observed, clientErr, obsErr)
				}
				return
			case "eof":
			default:
				want += last
			}
			if preserved != "" {
				upstream.Close()
				if !bytes.Equal(original.Bytes(), delivered.Bytes()) || string(client) != first+last || clientErr != nil {
					t.Fatalf("禁止转换的 SSE 未保留原始字节：%v", clientErr)
				}
				if obsErr != nil || string(observed) != first+last || obs.Trailer.Get(auditTrailer) != "" {
					t.Fatalf("禁止转换的 SSE 回放数据被改写：%v", obsErr)
				}
				return
			} else if mode != "detached" && (string(client) != want || clientErr != nil) {
				t.Fatalf("client got %d bytes, want %d, error %v", len(client), len(want), clientErr)
			}
			if obsErr != nil || string(observed) != want || !json.Valid([]byte(obs.Trailer.Get(auditTrailer))) {
				t.Fatalf("observed %d bytes, want %d, error %v, trailers %v", len(observed), len(want), obsErr, obs.Trailer)
			}
		})
	}
}

func TestStreamAttachContentEncoding(t *testing.T) {
	t.Run("preserves Content-Encoding on non-handoff responses", func(t *testing.T) {
		var streams relays
		req := httptest.NewRequest("POST", "/", nil)
		req.Header.Set(bodyHeader, "owner")
		h := http.Header{}
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Length", "42")
		resp := &http.Response{
			Request:       req,
			Header:        h,
			ContentLength: 42,
			Body:          io.NopCloser(strings.NewReader("compressed-payload")),
		}
		if err := streams.attach(resp); err != nil {
			t.Fatalf("attach returned unexpected error: %v", err)
		}
		if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("Content-Encoding = %q, want gzip", got)
		}
		if got := resp.Header.Get("Content-Length"); got != "42" {
			t.Fatalf("Content-Length = %q, want 42", got)
		}
	})

	t.Run("strips Content-Encoding when swapping in uncompressed handoff stream", func(t *testing.T) {
		var streams relays
		owner := &streamOwner{}
		streams.owners.Store("owner", owner)
		relay := &streamRelay{
			owner:   "owner",
			control: owner,
			ready:   make(chan *io.PipeWriter, 1),
			done:    make(chan struct{}),
		}
		streams.pending.Store("stream-id", relay)

		req := httptest.NewRequest("POST", "/", nil)
		req.Header.Set(bodyHeader, "owner")
		h := http.Header{}
		h.Set(streamHeader, "stream-id")
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Length", "21")
		resp := &http.Response{
			Request:       req,
			Header:        h,
			ContentLength: 21,
			Body:          io.NopCloser(strings.NewReader("gzip-marker-bytes")),
		}
		if err := streams.attach(resp); err != nil {
			t.Fatalf("attach returned unexpected error: %v", err)
		}
		defer resp.Body.Close()

		if got := resp.Header.Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want empty after stream handoff", got)
		}
		if got := resp.Header.Get("Content-Length"); got != "" {
			t.Fatalf("Content-Length = %q, want empty after stream handoff", got)
		}
		if resp.ContentLength != -1 {
			t.Fatalf("ContentLength = %d, want -1", resp.ContentLength)
		}

		writer := <-relay.ready
		go func() {
			_, _ = io.WriteString(writer, "data: plain-sse\n\n")
			_ = writer.Close()
		}()
		gotBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read handed-off body: %v", err)
		}
		if string(gotBody) != "data: plain-sse\n\n" {
			t.Fatalf("body = %q, want plain SSE", gotBody)
		}
	})
}
