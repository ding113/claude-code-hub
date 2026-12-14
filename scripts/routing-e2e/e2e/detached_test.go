package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/sse"
)

// Client-side failure modes of a committed stream. Each case must end with a
// final log row that carries the upstream usage CCH received.

// finalRow polls until the key's only request has a final status and returns
// the fields worth comparing between versions.
func finalRow(t *testing.T, keyID int, timeout time.Duration) (map[string]any, bool) {
	t.Helper()
	var row map[string]any
	ok := eventually(timeout, func() bool {
		rows := waitUsage(t, keyID, 1, time.Second)
		if len(rows) == 0 || rows[0].StatusCode == nil {
			return false
		}
		r := rows[0]
		row = map[string]any{
			"status":       *r.StatusCode,
			"inputTokens":  deref(r.InputTokens),
			"outputTokens": deref(r.OutputTokens),
			"hasError":     r.ErrorMessage != nil && *r.ErrorMessage != "",
		}
		return true
	})
	return row, ok
}

// checkNoProviderFailure fails when a client-caused abort was counted against
// one of the world's providers. A burst of such aborts could otherwise open a
// healthy provider's circuit. v0.9.8's count is recorded, not asserted.
func checkNoProviderFailure(t *testing.T, w *world, label string) {
	t.Helper()
	ids := make([]int, 0, len(w.Providers))
	for _, p := range w.Providers {
		ids = append(ids, p.ID)
	}
	raw, err := api.ProvidersHealth(context.Background(), ids...)
	if err != nil {
		t.Errorf("provider health: %v", err)
		return
	}
	var health map[string]struct {
		CircuitState string `json:"circuitState"`
		FailureCount int    `json:"failureCount"`
	}
	if err := json.Unmarshal(raw, &health); err != nil {
		t.Errorf("provider health: %v", err)
		return
	}
	failures := 0
	for _, p := range w.Providers {
		h, present := health[strconv.Itoa(p.ID)]
		if candidate && (!present || h.CircuitState == "") {
			t.Errorf("%s: missing circuit status for provider %d", label, p.ID)
			continue
		}
		failures += h.FailureCount
		if h.CircuitState != "" && h.CircuitState != "closed" {
			failures++
		}
	}
	observe(t, label+"ProviderFailures", failures)
	if failures > 0 && candidate {
		t.Errorf("%s: %d unexpected provider failure(s)", label, failures)
	}
}

// TestDetachedMeteringLongStream aborts one second into a stream that keeps
// producing for another minute. The upstream stays active the whole time, so
// the request must still be metered when it ends.
func TestDetachedMeteringLongStream(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	b := mock.Behavior{Chunks: 60, IntervalMillis: 1000, InputTokens: 777, OutputTokens: 333}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *result, 1)
	go func() {
		done <- messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "long detached"+directive(b), true, ""), callOpts{ctx: ctx})
	}()
	tag := w.tag("claude")
	if !eventually(10*time.Second, func() bool { return mockCtl.stats(t)[tag].Inflight >= 1 }) {
		cancel()
		t.Fatal("stream never reached upstream")
	}
	time.Sleep(time.Second)
	cancel()
	<-done
	row, ok := finalRow(t, w.Key.ID, 120*time.Second)
	if !ok {
		t.Fatal("no final usage row after client abort")
	}
	observe(t, "longAbortedStreamRow", row)
	if row["inputTokens"] != 777 || row["outputTokens"] != 333 {
		t.Errorf("long aborted stream not metered with upstream usage: %v", row)
	}
	checkNoProviderFailure(t, w, "longAbortedStream")
}

// TestDetachedMeteringMidEvent aborts while an SSE event is half written, so
// the gateway holds a partial line when the client leaves.
//
//   - before the stream is committed (no text has reached the client yet): the
//     request must end promptly; what it records is observed.
//   - after commit (the client has text): the detached drain must finish and
//     meter the full upstream usage.
func TestDetachedMeteringMidEvent(t *testing.T) {
	t.Parallel()
	b := mock.Behavior{Chunks: 8, SplitMillis: 400, InputTokens: 777, OutputTokens: 333}

	t.Run("precommit", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan *result, 1)
		go func() {
			done <- messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "mid event early"+directive(b), true, ""), callOpts{ctx: ctx})
		}()
		if !eventually(10*time.Second, func() bool { return mockCtl.stats(t)[w.tag("claude")].Inflight >= 1 }) {
			cancel()
			t.Fatal("stream never reached upstream")
		}
		// Events complete every 400ms; at 1s the first text delta is not out.
		time.Sleep(time.Second)
		cancel()
		res := <-done
		observe(t, "midEventPrecommitClientEvents", len(res.Events))
		aborted := time.Now()
		row, ok := finalRow(t, w.Key.ID, 90*time.Second)
		if !ok {
			t.Fatal("no final usage row after a pre-commit mid-event abort")
		}
		observe(t, "midEventPrecommitRow", row)
		if candidate && row["status"] != 499 {
			t.Errorf("client canceled before commitment: got %v, want 499", row)
		}
		if took := time.Since(aborted); took > 15*time.Second {
			t.Errorf("pre-commit abort finalized after %s; the upstream was held after the client left", took.Round(time.Second))
		}
		checkNoProviderFailure(t, w, "midEventPrecommit")
	})

	t.Run("postcommit", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		data, err := json.Marshal(anthropicBody("claude-sonnet-4-5", "mid event late"+directive(b), true, ""))
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/messages", bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = authHeaders("/v1/messages", w.Key.Secret)
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		// Two text deltas prove the stream is committed; the next event is
		// already half written when the client leaves.
		rd := sse.NewReader(resp.Body)
		deltas := 0
		for deltas < 2 {
			ev, err := rd.Next()
			if err != nil {
				t.Fatalf("stream ended before two text deltas: %v", err)
			}
			if ev.Name == "content_block_delta" {
				deltas++
			}
		}
		cancel()
		row, ok := finalRow(t, w.Key.ID, 60*time.Second)
		if !ok {
			t.Fatal("no final usage row after a post-commit mid-event abort")
		}
		observe(t, "midEventPostcommitRow", row)
		if row["inputTokens"] != 777 || row["outputTokens"] != 333 {
			t.Errorf("post-commit mid-event abort not metered with upstream usage: %v", row)
		}
		checkNoProviderFailure(t, w, "midEventPostcommit")
	})
}

// TestStalledReaderMetering keeps a stream's connection open without reading
// it. The response is far larger than the socket buffers on the way, so a
// gateway that couples upstream reads to client writes stalls with it.
//
// From 0.10.0 the gateway closes the public connection once client writes make
// no progress for FETCH_BODY_TIMEOUT, keeps the metering path alive and leaves
// the rest to the detached-stream policy. That deadline is asserted when the
// stack sets it low enough (CCH_E2E_FETCH_BODY_TIMEOUT_MS, from the stack's
// .env); otherwise the client stalls for 20s and then closes the connection
// itself, which v0.9.8 ends as 499 with input usage only. Either way the
// request must end with a final row: complete usage, or the input usage plus
// an abort record.
func TestStalledReaderMetering(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	// 2048 x 32 KiB = 64 MiB of SSE text in about four seconds.
	b := mock.Behavior{Chunks: 2048, ChunkBytes: 32 << 10, IntervalMillis: 1, InputTokens: 555, OutputTokens: 222}
	data, err := json.Marshal(anthropicBody("claude-sonnet-4-5", "stalled reader"+directive(b), true, ""))
	if err != nil {
		t.Fatal(err)
	}
	deadline := fetchBodyTimeout()
	assertDeadline := candidate && deadline <= 2*time.Minute
	stall := 20 * time.Second
	if assertDeadline {
		stall = deadline + 15*time.Second
	}
	// Leave time for the initial event and the post-stall read probe.
	ctx, cancel := context.WithTimeout(context.Background(), stall+time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/messages", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = authHeaders("/v1/messages", w.Key.Secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := stalledReaderClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	// Read the first event so the stream is committed, then stop reading.
	if _, err := bufio.NewReaderSize(resp.Body, 4096).ReadString('\n'); err != nil {
		t.Fatalf("first line: %v", err)
	}

	tag := w.tag("claude")
	stallEnd := time.Now().Add(stall)
	upstreamDone, meteredWhileStalled := false, false
	for time.Now().Before(stallEnd) {
		time.Sleep(time.Second)
		if !upstreamDone && mockCtl.stats(t)[tag].Inflight == 0 {
			upstreamDone = true
		}
		if !meteredWhileStalled {
			if rows := waitUsage(t, w.Key.ID, 0, 0); len(rows) > 0 && rows[0].StatusCode != nil {
				meteredWhileStalled = true
			}
		}
	}
	observe(t, "stalledReaderUpstreamFinished", upstreamDone)
	observe(t, "stalledReaderMeteredWhileStalled", meteredWhileStalled)

	// Probing reads part of the stream, which changes what is left to drain
	// after the close, so only probe where the deadline is under test.
	if assertDeadline {
		closed := closedByServer(resp.Body)
		observe(t, "stalledReaderClosedByServer", closed)
		if !closed {
			t.Errorf("public connection still open %s after client writes stopped (FETCH_BODY_TIMEOUT %s)", stall, deadline)
		}
	}
	resp.Body.Close()

	row, ok := finalRow(t, w.Key.ID, 90*time.Second)
	if !ok {
		t.Fatal("no final usage row for the stalled reader's request")
	}
	observe(t, "stalledReaderRow", row)
	switch {
	case row["inputTokens"] != 555:
		t.Errorf("stalled reader's request lost its upstream input usage: %v", row)
	case row["status"] == 200 && row["outputTokens"] != 222:
		t.Errorf("stalled reader's request finished without the full upstream usage: %v", row)
	case row["status"] != 200 && row["hasError"] != true:
		t.Errorf("stalled reader's request ended early without an abort record: %v", row)
	}
	checkNoProviderFailure(t, w, "stalledReader")
}

// fetchBodyTimeout is the stack's FETCH_BODY_TIMEOUT (CCH default 10 minutes).
func fetchBodyTimeout() time.Duration {
	ms, err := strconv.Atoi(os.Getenv("CCH_E2E_FETCH_BODY_TIMEOUT_MS"))
	if err != nil || ms <= 0 {
		return 10 * time.Minute
	}
	return time.Duration(ms) * time.Millisecond
}

// closedByServer reads what is left on a stalled response for up to five
// seconds. A connection the server already closed ends with what the proxies on
// the way still buffered; a live stream keeps delivering past 16 MiB.
func closedByServer(body io.ReadCloser) bool {
	const live = 16 << 20
	type outcome struct {
		n   int64
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		n, err := io.Copy(io.Discard, io.LimitReader(body, live))
		done <- outcome{n, err}
	}()
	select {
	case o := <-done:
		return o.n < live
	case <-time.After(5 * time.Second):
		body.Close()
		<-done
		return false
	}
}

// stalledReaderClient pins a small receive buffer so the kernel cannot absorb
// the response on the client's behalf.
func stalledReaderClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, _ string, c syscall.RawConn) error {
			var sockErr error
			err := c.Control(func(fd uintptr) {
				sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4096)
			})
			if err != nil {
				return err
			}
			return sockErr
		},
	}
	return &http.Client{Transport: &http.Transport{
		Proxy:              nil,
		DialContext:        dialer.DialContext,
		DisableKeepAlives:  true,
		DisableCompression: true,
		ReadBufferSize:     4096,
	}}
}
