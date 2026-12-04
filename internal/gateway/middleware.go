package gateway

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Herutriana44/HeLLM/internal/models"
	"github.com/Herutriana44/HeLLM/internal/utils"
)

// statusRecorder captures status codes without breaking streaming/websockets.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
		s.ResponseWriter.WriteHeader(code)
	}
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijacking not supported")
	}
	return h.Hijack()
}

func newRequestID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "req_" + time.Now().Format("20060102150405")
	}
	return "req_" + hex.EncodeToString(buf)
}

// requestIDMiddleware propagates X-Request-ID into logs and responses.
func (s *Server) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if id == "" {
			id = newRequestID()
		}
		ctx := utils.WithRequestID(r.Context(), id)
		ctx = utils.WithRequestContext(ctx, &utils.RequestContext{RequestID: id})
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// loggingMiddleware emits one structured JSON log line per request.
func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		workspaceID := utils.WorkspaceIDFrom(r.Context())
		model := ""
		provider := ""
		promptTokens, completionTokens := 0, 0
		if rc := utils.RequestContextFrom(r.Context()); rc != nil {
			workspaceID = rc.WorkspaceID
			model = rc.Model
			provider = rc.Provider
			promptTokens = rc.PromptTokens
			completionTokens = rc.CompletionTokens
		}
		s.logger.Info("gateway request",
			"request_id", utils.RequestIDFrom(r.Context()),
			"workspace_id", workspaceID,
			"model", model,
			"provider", provider,
			"prompt_tokens", promptTokens,
			"completion_tokens", completionTokens,
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"latency_ms", time.Since(start).Milliseconds(),
			"bytes", rec.bytes,
		)
		s.metrics.Inc("gateway_http_requests_total", map[string]string{
			"path": r.URL.Path, "method": r.Method, "status": strconv.Itoa(status),
		})
	})
}

// bodyLimitMiddleware caps request bodies (uploads included).
func (s *Server) bodyLimitMiddleware(next http.Handler) http.Handler {
	if s.cfg.Server.MaxBodyBytes <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, s.cfg.Server.MaxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

type bucket struct {
	tokens float64
	last   time.Time
}

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	rate    float64
	burst   float64
}

func newRateLimiter(rate float64, burst int) *rateLimiter {
	return &rateLimiter{buckets: map[string]*bucket{}, rate: rate, burst: float64(burst)}
}

func (l *rateLimiter) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// rateLimitMiddleware applies a per-workspace (or per-IP) token bucket.
func (s *Server) rateLimitMiddleware(next http.Handler) http.Handler {
	if s.limiter == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := utils.WorkspaceIDFrom(r.Context())
		if key == "" {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				host = r.RemoteAddr
			}
			key = host
		}
		if !s.limiter.allow(key) {
			writeError(w, r, models.ErrRateLimited(nil))
			return
		}
		next.ServeHTTP(w, r)
	})
}
