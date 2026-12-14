// Command mockupstream runs the scriptable upstream LLM mock used by the routing
// E2E, upgrade and load suites.
//
// The data listener serves upstream traffic (point CCH providers at it). The
// control listener serves the test control API; bind it to loopback or a
// private network only.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
)

func main() {
	dataAddr := flag.String("listen", "127.0.0.1:18080", "data listener address")
	controlAddr := flag.String("control", "127.0.0.1:18081", "control API listener address")
	record := flag.Bool("record", true, "keep a request log for assertions (disable for load runs)")
	recordLimit := flag.Int("record-limit", 20000, "max request log entries")
	recordBody := flag.Int("record-body", 64<<10, "store request bodies up to this many bytes")
	maxBody := flag.Int64("max-body", 512<<20, "reject request bodies larger than this")
	maxStall := flag.Duration("max-stall", 15*time.Minute, "max time a stalled response stays open")
	flag.Parse()

	srv := mock.NewServer(mock.Options{
		Record:          *record,
		RecordLimit:     *recordLimit,
		RecordBodyLimit: *recordBody,
		MaxBodyBytes:    *maxBody,
		MaxStall:        *maxStall,
	})

	data := &http.Server{Addr: *dataAddr, Handler: srv.Data(), ReadHeaderTimeout: 30 * time.Second}
	control := &http.Server{Addr: *controlAddr, Handler: srv.Control(), ReadHeaderTimeout: 10 * time.Second}

	errs := make(chan error, 2)
	for _, s := range []*http.Server{data, control} {
		go func(s *http.Server) {
			log.Printf("mockupstream listening on %s", s.Addr)
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}(s)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errs:
		log.Fatalf("mockupstream: %v", err)
	case <-sig:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = data.Shutdown(ctx)
	_ = control.Shutdown(ctx)
}
