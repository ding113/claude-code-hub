package mock

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Options configures a Server.
type Options struct {
	// Record keeps a bounded log of received requests for assertions. Disable it
	// for load runs.
	Record bool
	// RecordLimit bounds the request log (oldest entries are dropped).
	RecordLimit int
	// RecordBodyLimit keeps request bodies up to this size in the log.
	RecordBodyLimit int
	// MaxBodyBytes rejects larger request bodies with 413.
	MaxBodyBytes int64
	// MaxStall bounds how long a stalled response waits for the client to leave.
	MaxStall time.Duration
}

// Record describes one request received on the data listener.
type Record struct {
	Seq        int64     `json:"seq"`
	Time       time.Time `json:"time"`
	Provider   string    `json:"provider"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Query      string    `json:"query,omitempty"`
	Format     string    `json:"format"`
	Model      string    `json:"model,omitempty"`
	Stream     bool      `json:"stream"`
	BodyBytes  int       `json:"bodyBytes"`
	BodySHA256 string    `json:"bodySha256"`
	Body       string    `json:"body,omitempty"`
	// BodyHead and BodyTail keep the edges of bodies too large for Body, so
	// tests can check rewrites near the start or end of big requests.
	BodyHead  string            `json:"bodyHead,omitempty"`
	BodyTail  string            `json:"bodyTail,omitempty"`
	Headers   map[string]string `json:"headers"`
	Directive bool              `json:"directive"`
	Status    int               `json:"status"`
}

// ProviderStats are per-provider counters exposed by the control API.
type ProviderStats struct {
	Requests    int64 `json:"requests"`
	Inflight    int64 `json:"inflight"`
	MaxInflight int64 `json:"maxInflight"`
	Errors      int64 `json:"errors"`
}

type providerState struct {
	behavior    Behavior
	failedSoFar int
	requests    atomic.Int64
	inflight    atomic.Int64
	maxInflight atomic.Int64
	errors      atomic.Int64
}

// Server is the mock upstream. Data() serves upstream traffic; Control() serves
// the test control API and must only be exposed to the test driver.
type Server struct {
	opts Options

	mu        sync.Mutex
	providers map[string]*providerState
	records   []Record
	seq       atomic.Int64
}

// NewServer builds a Server with the given options.
func NewServer(opts Options) *Server {
	if opts.RecordLimit <= 0 {
		opts.RecordLimit = 20000
	}
	if opts.RecordBodyLimit < 0 {
		opts.RecordBodyLimit = 0
	}
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = 512 << 20
	}
	if opts.MaxStall <= 0 {
		opts.MaxStall = 15 * time.Minute
	}
	return &Server{opts: opts, providers: map[string]*providerState{}}
}

func (s *Server) provider(tag string) *providerState {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.providers[tag]
	if !ok {
		p = &providerState{}
		s.providers[tag] = p
	}
	return p
}

// resolveBehavior returns the effective behavior for one request of provider p.
func (s *Server) resolveBehavior(p *providerState, directive Behavior, hasDirective bool) Behavior {
	s.mu.Lock()
	b := p.behavior
	if b.Status >= 400 && b.FailFirst > 0 {
		if p.failedSoFar >= b.FailFirst {
			b.Status = 0
		} else {
			p.failedSoFar++
		}
	}
	s.mu.Unlock()
	if hasDirective {
		b = b.overlay(directive)
	}
	return b.WithDefaults()
}

// ProviderTag identifies the configured provider by its API key. Keys of the
// form "mock-<tag>" map to <tag>; other keys are used verbatim.
func ProviderTag(r *http.Request) string {
	key := r.Header.Get("x-api-key")
	if key == "" {
		if auth := r.Header.Get("Authorization"); auth != "" {
			key = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}
	if key == "" {
		key = r.Header.Get("x-goog-api-key")
	}
	if key == "" {
		key = r.URL.Query().Get("key")
	}
	if key == "" {
		return "anonymous"
	}
	return strings.TrimPrefix(key, "mock-")
}

// Wire formats the mock recognizes.
const (
	FormatAnthropic      = "anthropic"
	FormatAnthropicCount = "anthropic_count_tokens"
	FormatChat           = "openai_chat"
	FormatResponses      = "openai_responses"
	FormatGemini         = "gemini"
	FormatGeminiCount    = "gemini_count_tokens"
	FormatModels         = "models"
	FormatUnknown        = "unknown"
)

// DetectFormat maps a request path to a wire format.
func DetectFormat(path string) string {
	switch {
	case strings.HasSuffix(path, "/messages/count_tokens"):
		return FormatAnthropicCount
	case strings.HasSuffix(path, "/messages"):
		return FormatAnthropic
	case strings.HasSuffix(path, "/chat/completions"):
		return FormatChat
	case strings.HasSuffix(path, "/responses"):
		return FormatResponses
	case strings.Contains(path, ":countTokens"):
		return FormatGeminiCount
	case strings.Contains(path, ":generateContent"), strings.Contains(path, ":streamGenerateContent"):
		return FormatGemini
	case strings.HasSuffix(path, "/models"):
		return FormatModels
	}
	return FormatUnknown
}

var geminiModelInPath = regexp.MustCompile(`/models/([^/:]+):`)

type bodyFields struct {
	Model  string `json:"model"`
	Stream *bool  `json:"stream"`
}

// Data returns the upstream handler.
func (s *Server) Data() http.Handler {
	return http.HandlerFunc(s.serveData)
}

func (s *Server) serveData(w http.ResponseWriter, r *http.Request) {
	format := DetectFormat(r.URL.Path)
	tag := ProviderTag(r)
	p := s.provider(tag)
	p.requests.Add(1)
	cur := p.inflight.Add(1)
	for {
		prev := p.maxInflight.Load()
		if cur <= prev || p.maxInflight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer p.inflight.Add(-1)

	if format == FormatResponses && isWebSocketUpgrade(r) {
		s.serveResponsesWebSocket(w, r, p, tag)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, s.opts.MaxBodyBytes+1))
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if int64(len(body)) > s.opts.MaxBodyBytes {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}

	var fields bodyFields
	if len(body) > 0 && (body[0] == '{' || body[0] == ' ' || body[0] == '\n') {
		_ = json.Unmarshal(body, &fields)
	}
	stream := fields.Stream != nil && *fields.Stream
	model := fields.Model
	if format == FormatGemini {
		stream = strings.Contains(r.URL.Path, ":streamGenerateContent")
		if m := geminiModelInPath.FindStringSubmatch(r.URL.Path); m != nil {
			model = m[1]
		}
	}
	if model == "" {
		model = "mock-model"
	}

	directive, hasDirective := ParseDirective(body)
	behavior := s.resolveBehavior(p, directive, hasDirective)

	rec := Record{
		Time:      time.Now(),
		Provider:  tag,
		Method:    r.Method,
		Path:      r.URL.Path,
		Query:     redactQuery(r.URL.RawQuery),
		Format:    format,
		Model:     model,
		Stream:    stream,
		BodyBytes: len(body),
		Directive: hasDirective,
		Status:    http.StatusOK,
	}
	if behavior.Status >= 400 {
		rec.Status = behavior.Status
	}
	rec = s.store(rec, body, r.Header)

	if behavior.TTFBMillis > 0 {
		select {
		case <-time.After(time.Duration(behavior.TTFBMillis) * time.Millisecond):
		case <-r.Context().Done():
			return
		}
	}

	if behavior.Status >= 400 {
		p.errors.Add(1)
		writeError(w, format, behavior)
		return
	}

	resp := responder{
		w:        w,
		r:        r,
		b:        behavior,
		model:    model,
		id:       strconv.FormatInt(rec.Seq, 10),
		provider: tag,
		maxStall: s.opts.MaxStall,
	}
	switch format {
	case FormatAnthropic:
		resp.anthropic(stream)
	case FormatAnthropicCount:
		writeJSON(w, http.StatusOK, map[string]any{"input_tokens": behavior.InputTokens})
	case FormatChat:
		resp.chat(stream)
	case FormatResponses:
		resp.responses(stream)
	case FormatGemini:
		resp.gemini(stream, r.URL.Query().Get("alt") == "sse")
	case FormatGeminiCount:
		writeJSON(w, http.StatusOK, map[string]any{"totalTokens": behavior.InputTokens})
	case FormatModels:
		writeModels(w, r.URL.Path)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"message": "mock: unknown path " + r.URL.Path}})
	}
}

// bodyEdgeBytes is how much of each end of a large body a record keeps.
const bodyEdgeBytes = 2048

// store assigns a sequence number and, when recording, keeps the record.
func (s *Server) store(rec Record, body []byte, headers http.Header) Record {
	if !s.opts.Record {
		rec.Seq = s.seq.Add(1)
		return rec
	}
	sum := sha256.Sum256(body)
	rec.BodySHA256 = hex.EncodeToString(sum[:])
	rec.Headers = redactHeaders(headers)
	if len(body) <= s.opts.RecordBodyLimit {
		rec.Body = string(body)
	} else {
		edge := min(len(body), bodyEdgeBytes)
		rec.BodyHead = string(body[:edge])
		rec.BodyTail = string(body[len(body)-edge:])
	}
	s.mu.Lock()
	rec.Seq = s.seq.Add(1)
	s.records = append(s.records, rec)
	if over := len(s.records) - s.opts.RecordLimit; over > 0 {
		s.records = append(s.records[:0:0], s.records[over:]...)
	}
	s.mu.Unlock()
	return rec
}

func redactHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		lk := strings.ToLower(k)
		switch lk {
		case "authorization", "x-api-key", "x-goog-api-key", "proxy-authorization", "cookie":
			out[lk] = "<redacted>"
		default:
			out[lk] = strings.Join(v, ", ")
		}
	}
	return out
}

func redactQuery(q string) string {
	if !strings.Contains(q, "key=") {
		return q
	}
	parts := strings.Split(q, "&")
	for i, part := range parts {
		if strings.HasPrefix(part, "key=") {
			parts[i] = "key=<redacted>"
		}
	}
	return strings.Join(parts, "&")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Control returns the control API handler.
//
//	GET    /_mock/health
//	POST   /_mock/reset                 clear records, behaviors and counters
//	PUT    /_mock/behavior/{tag}        set provider behavior (JSON Behavior)
//	DELETE /_mock/behavior/{tag}        clear provider behavior
//	GET    /_mock/requests?provider=&since=&limit=
//	GET    /_mock/stats
func (s *Server) Control() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_mock/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /_mock/reset", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.providers = map[string]*providerState{}
		s.records = nil
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("PUT /_mock/behavior/{tag}", func(w http.ResponseWriter, r *http.Request) {
		var b Behavior
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		p := s.provider(r.PathValue("tag"))
		s.mu.Lock()
		p.behavior = b
		p.failedSoFar = 0
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, b)
	})
	mux.HandleFunc("DELETE /_mock/behavior/{tag}", func(w http.ResponseWriter, r *http.Request) {
		p := s.provider(r.PathValue("tag"))
		s.mu.Lock()
		p.behavior = Behavior{}
		p.failedSoFar = 0
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /_mock/requests", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		provider := q.Get("provider")
		s.mu.Lock()
		out := make([]Record, 0, len(s.records))
		for _, rec := range s.records {
			if rec.Seq <= since || (provider != "" && rec.Provider != provider) {
				continue
			}
			out = append(out, rec)
		}
		last := s.seq.Load()
		s.mu.Unlock()
		if limit > 0 && len(out) > limit {
			out = out[len(out)-limit:]
		}
		writeJSON(w, http.StatusOK, map[string]any{"lastSeq": last, "requests": out})
	})
	mux.HandleFunc("GET /_mock/stats", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Stats())
	})
	return mux
}

// Stats snapshots per-provider counters.
func (s *Server) Stats() map[string]ProviderStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]ProviderStats, len(s.providers))
	for tag, p := range s.providers {
		out[tag] = ProviderStats{
			Requests:    p.requests.Load(),
			Inflight:    p.inflight.Load(),
			MaxInflight: p.maxInflight.Load(),
			Errors:      p.errors.Load(),
		}
	}
	return out
}
