package mock

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

type wsCreate struct {
	Type     string `json:"type"`
	Model    string `json:"model"`
	Response *struct {
		Model string `json:"model"`
	} `json:"response"`
}

// serveResponsesWebSocket implements the Responses WebSocket mode: every
// "response.create" message is answered with the same event sequence the SSE
// transport uses, one JSON text frame per event.
func (s *Server) serveResponsesWebSocket(w http.ResponseWriter, r *http.Request, p *providerState, tag string) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(s.opts.MaxBodyBytes)
	// After an HTTP upgrade the request context does not observe a peer
	// closing the socket. Keep one reader active during TTFB delays and stalls.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	r = r.WithContext(ctx)
	requests := make(chan []byte)
	go func() {
		defer close(requests)
		defer cancel()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			select {
			case requests <- data:
			case <-ctx.Done():
				return
			}
		}
	}()
	for data := range requests {
		var msg wsCreate
		if json.Unmarshal(data, &msg) != nil || msg.Type != "response.create" {
			continue
		}
		model := msg.Model
		if model == "" && msg.Response != nil {
			model = msg.Response.Model
		}
		if model == "" {
			model = "mock-model"
		}
		directive, hasDirective := ParseDirective(data)
		behavior := s.resolveBehavior(p, directive, hasDirective)
		rec := Record{
			Time: time.Now(), Provider: tag, Method: "WS", Path: r.URL.Path,
			Format: FormatResponses, Model: model, Stream: true,
			BodyBytes: len(data), Directive: hasDirective, Status: http.StatusOK,
		}
		if behavior.Status >= 400 {
			rec.Status = behavior.Status
		}
		rec = s.store(rec, data, r.Header)

		if behavior.TTFBMillis > 0 {
			select {
			case <-time.After(time.Duration(behavior.TTFBMillis) * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
		if behavior.Status >= 400 {
			p.errors.Add(1)
			ev, _ := json.Marshal(map[string]any{
				"type": "error", "status": behavior.Status,
				"error": map[string]any{"type": errorType(behavior.Status), "message": behavior.ErrorMessage},
			})
			if conn.Write(ctx, websocket.MessageText, ev) != nil {
				return
			}
			continue
		}
		dropped := false
		rs := responder{
			r: r, b: behavior, model: model, id: strconv.FormatInt(rec.Seq, 10),
			provider: tag, maxStall: s.opts.MaxStall,
			abort: func() { dropped = true; conn.CloseNow() },
		}
		rs.responsesEvents(func(ev map[string]any) bool {
			frame, err := json.Marshal(ev)
			if err != nil {
				return false
			}
			return conn.Write(ctx, websocket.MessageText, frame) == nil
		})
		if dropped || ctx.Err() != nil {
			return
		}
	}
}
