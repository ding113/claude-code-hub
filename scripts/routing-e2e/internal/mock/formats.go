package mock

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// responder writes one successful completion in a given wire format, honoring
// chunking, pacing, stall and drop behaviors.
type responder struct {
	w        http.ResponseWriter
	r        *http.Request
	b        Behavior
	model    string
	id       string
	provider string
	maxStall time.Duration
	// abort ends the transport abruptly for DropAfter. nil aborts the HTTP
	// response via http.ErrAbortHandler.
	abort func()
}

// chunkText returns the i-th text delta. Content is plain ASCII so it never
// needs JSON escaping and its size is exact.
func (rs *responder) chunkText(i int) string {
	head := fmt.Sprintf("[%s#%d]", rs.provider, i)
	if len(head) >= rs.b.ChunkBytes {
		return head
	}
	return head + strings.Repeat("x", rs.b.ChunkBytes-len(head))
}

func (rs *responder) fullText() string {
	var sb strings.Builder
	sb.Grow(rs.b.Chunks * rs.b.ChunkBytes)
	for i := 0; i < rs.b.Chunks; i++ {
		sb.WriteString(rs.chunkText(i))
	}
	return sb.String()
}

func (rs *responder) startSSE() {
	h := rs.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Mock-Provider", rs.provider)
	rs.w.WriteHeader(http.StatusOK)
	rs.flush()
}

func (rs *responder) flush() {
	_ = http.NewResponseController(rs.w).Flush()
}

// event writes one SSE event; name may be empty.
func (rs *responder) event(name string, payload any) bool {
	data, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	var sb strings.Builder
	if name != "" {
		sb.WriteString("event: ")
		sb.WriteString(name)
		sb.WriteString("\n")
	}
	sb.WriteString("data: ")
	sb.Write(data)
	sb.WriteString("\n\n")
	frame := []byte(sb.String())
	if rs.b.SplitMillis > 0 {
		half := len(frame) / 2
		if _, err := rs.w.Write(frame[:half]); err != nil {
			return false
		}
		rs.flush()
		select {
		case <-time.After(time.Duration(rs.b.SplitMillis) * time.Millisecond):
		case <-rs.r.Context().Done():
			return false
		}
		frame = frame[half:]
	}
	if _, err := rs.w.Write(frame); err != nil {
		return false
	}
	rs.flush()
	return rs.r.Context().Err() == nil
}

// beforeChunk applies pacing, stall and drop before text chunk i is written.
// It returns false when the stream must end (client gone or stalled out).
func (rs *responder) beforeChunk(i int) bool {
	if rs.b.DropAfter > 0 && i == rs.b.DropAfter {
		if rs.abort != nil {
			rs.abort()
			return false
		}
		// Abort the connection without finishing the response body.
		panic(http.ErrAbortHandler)
	}
	if rs.b.StallAfter > 0 && i == rs.b.StallAfter {
		select {
		case <-rs.r.Context().Done():
		case <-time.After(rs.maxStall):
		}
		return false
	}
	if i > 0 && rs.b.IntervalMillis > 0 {
		select {
		case <-time.After(time.Duration(rs.b.IntervalMillis) * time.Millisecond):
		case <-rs.r.Context().Done():
			return false
		}
	}
	return rs.r.Context().Err() == nil
}

// --- Anthropic Messages ---

func (rs *responder) anthropicUsage() map[string]any {
	return map[string]any{
		"input_tokens":                rs.b.InputTokens,
		"output_tokens":               rs.b.OutputTokens,
		"cache_creation_input_tokens": rs.b.CacheCreateTokens,
		"cache_read_input_tokens":     rs.b.CacheReadTokens,
	}
}

func (rs *responder) anthropic(stream bool) {
	msgID := "msg_mock_" + rs.id
	if !stream {
		rs.w.Header().Set("X-Mock-Provider", rs.provider)
		writeJSON(rs.w, http.StatusOK, map[string]any{
			"id":            msgID,
			"type":          "message",
			"role":          "assistant",
			"model":         rs.model,
			"content":       []any{map[string]any{"type": "text", "text": rs.fullText()}},
			"stop_reason":   "end_turn",
			"stop_sequence": nil,
			"usage":         rs.anthropicUsage(),
		})
		return
	}
	rs.startSSE()
	startUsage := rs.anthropicUsage()
	startUsage["output_tokens"] = 1
	if !rs.event("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": msgID, "type": "message", "role": "assistant", "model": rs.model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": startUsage,
		},
	}) {
		return
	}
	if !rs.event("content_block_start", map[string]any{
		"type": "content_block_start", "index": 0,
		"content_block": map[string]any{"type": "text", "text": ""},
	}) {
		return
	}
	rs.event("ping", map[string]any{"type": "ping"})
	for i := 0; i < rs.b.Chunks; i++ {
		if !rs.beforeChunk(i) {
			return
		}
		if !rs.event("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": rs.chunkText(i)},
		}) {
			return
		}
	}
	rs.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	rs.event("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": rs.b.OutputTokens},
	})
	rs.event("message_stop", map[string]any{"type": "message_stop"})
}

// --- OpenAI Chat Completions ---

func (rs *responder) chatUsage() map[string]any {
	return map[string]any{
		"prompt_tokens":         rs.b.InputTokens,
		"completion_tokens":     rs.b.OutputTokens,
		"total_tokens":          rs.b.InputTokens + rs.b.OutputTokens,
		"prompt_tokens_details": map[string]any{"cached_tokens": rs.b.CacheReadTokens},
	}
}

func (rs *responder) chat(stream bool) {
	id := "chatcmpl-mock-" + rs.id
	created := time.Now().Unix()
	if !stream {
		rs.w.Header().Set("X-Mock-Provider", rs.provider)
		writeJSON(rs.w, http.StatusOK, map[string]any{
			"id": id, "object": "chat.completion", "created": created, "model": rs.model,
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": rs.fullText()},
				"finish_reason": "stop",
			}},
			"usage": rs.chatUsage(),
		})
		return
	}
	rs.startSSE()
	chunk := func(delta map[string]any, finish any) map[string]any {
		return map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": rs.model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
		}
	}
	if !rs.event("", chunk(map[string]any{"role": "assistant", "content": ""}, nil)) {
		return
	}
	for i := 0; i < rs.b.Chunks; i++ {
		if !rs.beforeChunk(i) {
			return
		}
		if !rs.event("", chunk(map[string]any{"content": rs.chunkText(i)}, nil)) {
			return
		}
	}
	rs.event("", chunk(map[string]any{}, "stop"))
	rs.event("", map[string]any{
		"id": id, "object": "chat.completion.chunk", "created": created, "model": rs.model,
		"choices": []any{}, "usage": rs.chatUsage(),
	})
	_, _ = rs.w.Write([]byte("data: [DONE]\n\n"))
	rs.flush()
}

// --- OpenAI Responses ---

func (rs *responder) responsesUsage() map[string]any {
	return map[string]any{
		"input_tokens":          rs.b.InputTokens,
		"input_tokens_details":  map[string]any{"cached_tokens": rs.b.CacheReadTokens},
		"output_tokens":         rs.b.OutputTokens,
		"output_tokens_details": map[string]any{"reasoning_tokens": 0},
		"total_tokens":          rs.b.InputTokens + rs.b.OutputTokens,
	}
}

func (rs *responder) responseObject(status string, output []any, usage any) map[string]any {
	return map[string]any{
		"id": "resp_mock_" + rs.id, "object": "response", "created_at": time.Now().Unix(),
		"status": status, "model": rs.model, "output": output, "usage": usage,
	}
}

func (rs *responder) responsesMessage(status, text string) map[string]any {
	content := []any{}
	if status == "completed" {
		content = []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}
	}
	return map[string]any{
		"type": "message", "id": "msg_mock_" + rs.id, "status": status,
		"role": "assistant", "content": content,
	}
}

// responsesEvents emits the Responses streaming event sequence through emit.
// emit returns false to stop. It is shared by SSE and WebSocket transports.
func (rs *responder) responsesEvents(emit func(map[string]any) bool) {
	seq := 0
	send := func(ev map[string]any) bool {
		ev["sequence_number"] = seq
		seq++
		return emit(ev)
	}
	itemID := "msg_mock_" + rs.id
	if !send(map[string]any{"type": "response.created", "response": rs.responseObject("in_progress", []any{}, nil)}) {
		return
	}
	if !send(map[string]any{"type": "response.in_progress", "response": rs.responseObject("in_progress", []any{}, nil)}) {
		return
	}
	if !send(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": rs.responsesMessage("in_progress", "")}) {
		return
	}
	if !send(map[string]any{
		"type": "response.content_part.added", "item_id": itemID, "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
	}) {
		return
	}
	for i := 0; i < rs.b.Chunks; i++ {
		if !rs.beforeChunk(i) {
			return
		}
		if !send(map[string]any{
			"type": "response.output_text.delta", "item_id": itemID, "output_index": 0,
			"content_index": 0, "delta": rs.chunkText(i),
		}) {
			return
		}
	}
	text := rs.fullText()
	send(map[string]any{"type": "response.output_text.done", "item_id": itemID, "output_index": 0, "content_index": 0, "text": text})
	send(map[string]any{
		"type": "response.content_part.done", "item_id": itemID, "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}},
	})
	done := rs.responsesMessage("completed", text)
	send(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": done})
	send(map[string]any{"type": "response.completed", "response": rs.responseObject("completed", []any{done}, rs.responsesUsage())})
}

func (rs *responder) responses(stream bool) {
	if !stream {
		rs.w.Header().Set("X-Mock-Provider", rs.provider)
		writeJSON(rs.w, http.StatusOK, rs.responseObject("completed",
			[]any{rs.responsesMessage("completed", rs.fullText())}, rs.responsesUsage()))
		return
	}
	rs.startSSE()
	rs.responsesEvents(func(ev map[string]any) bool {
		name, _ := ev["type"].(string)
		return rs.event(name, ev)
	})
}

// --- Gemini generateContent ---

func (rs *responder) geminiUsage(final bool) map[string]any {
	out := 0
	if final {
		out = rs.b.OutputTokens
	}
	return map[string]any{
		"promptTokenCount":        rs.b.InputTokens,
		"candidatesTokenCount":    out,
		"totalTokenCount":         rs.b.InputTokens + out,
		"cachedContentTokenCount": rs.b.CacheReadTokens,
	}
}

func (rs *responder) geminiChunk(text string, final bool) map[string]any {
	cand := map[string]any{
		"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}},
		"index":   0,
	}
	if final {
		cand["finishReason"] = "STOP"
	}
	return map[string]any{
		"candidates":    []any{cand},
		"usageMetadata": rs.geminiUsage(final),
		"modelVersion":  rs.model,
		"responseId":    "mock-" + rs.id,
	}
}

func (rs *responder) gemini(stream, sse bool) {
	if !stream {
		rs.w.Header().Set("X-Mock-Provider", rs.provider)
		writeJSON(rs.w, http.StatusOK, rs.geminiChunk(rs.fullText(), true))
		return
	}
	if sse {
		rs.startSSE()
		for i := 0; i < rs.b.Chunks; i++ {
			if !rs.beforeChunk(i) {
				return
			}
			if !rs.event("", rs.geminiChunk(rs.chunkText(i), i == rs.b.Chunks-1)) {
				return
			}
		}
		return
	}
	// Non-SSE streaming: a JSON array written incrementally.
	rs.w.Header().Set("Content-Type", "application/json")
	rs.w.Header().Set("X-Mock-Provider", rs.provider)
	rs.w.WriteHeader(http.StatusOK)
	_, _ = rs.w.Write([]byte("["))
	for i := 0; i < rs.b.Chunks; i++ {
		if !rs.beforeChunk(i) {
			return
		}
		data, _ := json.Marshal(rs.geminiChunk(rs.chunkText(i), i == rs.b.Chunks-1))
		if i > 0 {
			_, _ = rs.w.Write([]byte(",\n"))
		}
		_, _ = rs.w.Write(data)
		rs.flush()
	}
	_, _ = rs.w.Write([]byte("]"))
	rs.flush()
}

// --- errors and model lists ---

func errorType(status int) string {
	switch {
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status == 529:
		return "overloaded_error"
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status >= 500:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

func geminiStatus(status int) string {
	switch {
	case status == http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case status == http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case status == http.StatusForbidden:
		return "PERMISSION_DENIED"
	case status >= 500:
		return "INTERNAL"
	default:
		return "INVALID_ARGUMENT"
	}
}

func writeError(w http.ResponseWriter, format string, b Behavior) {
	w.Header().Set("X-Mock-Error", "1")
	switch format {
	case FormatAnthropic, FormatAnthropicCount:
		writeJSON(w, b.Status, map[string]any{
			"type":  "error",
			"error": map[string]any{"type": errorType(b.Status), "message": b.ErrorMessage},
		})
	case FormatGemini, FormatGeminiCount:
		writeJSON(w, b.Status, map[string]any{
			"error": map[string]any{"code": b.Status, "message": b.ErrorMessage, "status": geminiStatus(b.Status)},
		})
	default:
		writeJSON(w, b.Status, map[string]any{
			"error": map[string]any{"message": b.ErrorMessage, "type": errorType(b.Status), "code": nil},
		})
	}
}

// MockModels lists the model ids the mock advertises.
var MockModels = []string{
	"claude-sonnet-4-5", "claude-haiku-4-5", "gpt-5.1", "gpt-5.1-codex", "gemini-2.5-pro", "gemini-2.5-flash",
}

func writeModels(w http.ResponseWriter, path string) {
	if strings.Contains(path, "/v1beta/") {
		models := make([]any, 0, len(MockModels))
		for _, id := range MockModels {
			models = append(models, map[string]any{"name": "models/" + id, "displayName": id})
		}
		writeJSON(w, http.StatusOK, map[string]any{"models": models})
		return
	}
	data := make([]any, 0, len(MockModels))
	for _, id := range MockModels {
		data = append(data, map[string]any{
			"id": id, "object": "model", "type": "model", "display_name": id,
			"created": 0, "created_at": "2025-01-01T00:00:00Z", "owned_by": "mock",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data, "has_more": false})
}
