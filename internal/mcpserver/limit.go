package mcpserver

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/Aohzan/kartenn/internal/apikey"
)

// Rate limits. A key makes keyBurst requests at once, then one every
// keyEvery: an assistant calls a few tools per answer. An address gets
// failureBurst failed attempts (unknown key or upload URL), then one every
// failureEvery: beyond, its failures are answered 429 and no longer
// logged, but for one line a minute. A valid key is never refused because
// of the failures of its address: behind a reverse proxy, every client
// shares the proxy's.
const (
	keyBurst     = 30
	keyEvery     = time.Second
	failureBurst = 20
	failureEvery = 3 * time.Second
	logEvery     = time.Minute
	// maxBuckets bounds the memory of a limiter; beyond, it forgets the
	// buckets, which only lets bursts through again.
	maxBuckets = 10000
)

// limiter holds token buckets by name.
type limiter struct {
	burst float64
	every time.Duration
	now   func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
	// loggedAt and silenced throttle the log lines of the bucket.
	loggedAt time.Time
	silenced int
}

func newLimiter(burst int, every time.Duration, now func() time.Time) *limiter {
	return &limiter{burst: float64(burst), every: every, now: now, buckets: map[string]*bucket{}}
}

// refill returns the bucket of name with the tokens earned since its last
// use; the caller holds mu.
func (l *limiter) refill(name string, now time.Time) *bucket {
	b, ok := l.buckets[name]
	if !ok {
		if len(l.buckets) >= maxBuckets {
			l.sweep(now)
		}
		b = &bucket{tokens: l.burst, at: now}
		l.buckets[name] = b
		return b
	}
	b.tokens = min(l.burst, b.tokens+float64(now.Sub(b.at))/float64(l.every))
	b.at = now
	return b
}

// sweep forgets the full buckets, or all of them when none is full.
func (l *limiter) sweep(now time.Time) {
	for name, b := range l.buckets {
		if b.tokens+float64(now.Sub(b.at))/float64(l.every) >= l.burst && now.Sub(b.loggedAt) >= logEvery {
			delete(l.buckets, name)
		}
	}
	if len(l.buckets) >= maxBuckets {
		clear(l.buckets)
	}
}

// take takes a token of name, and tells whether there was one.
func (l *limiter) take(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.refill(name, l.now())
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// shouldLog tells whether an event of name may be logged: once every
// logEvery. It returns how many were not logged since the last line.
func (l *limiter) shouldLog(name string) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.refill(name, now)
	if !b.loggedAt.IsZero() && now.Sub(b.loggedAt) < logEvery {
		b.silenced++
		return false, 0
	}
	silenced := b.silenced
	b.loggedAt, b.silenced = now, 0
	return true, silenced
}

// clientIP is the address of the client of a request, without its port.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// attempt is the state of a request to Path, shared by limitFailures and
// verify through the context.
type attempt struct {
	ip string
	// limited is set by verify when the address has no failure left.
	limited bool
}

type attemptKey struct{}

// limitFailures answers 429 instead of 401 to an address that has no
// failure left, which verify tells through the request's attempt.
func (s *Server) limitFailures(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := &attempt{ip: clientIP(r)}
		next.ServeHTTP(&failureWriter{ResponseWriter: w, attempt: a}, r.WithContext(context.WithValue(r.Context(), attemptKey{}, a)))
	})
}

// failureWriter turns the 401 of a limited attempt into a 429.
type failureWriter struct {
	http.ResponseWriter
	attempt *attempt
}

func (w *failureWriter) WriteHeader(status int) {
	if status == http.StatusUnauthorized && w.attempt.limited {
		w.Header().Del("WWW-Authenticate")
		w.Header().Set("Retry-After", strconv.Itoa(int(failureEvery/time.Second)))
		status = http.StatusTooManyRequests
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *failureWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// failed counts a failed attempt of an address, logs it within the limits
// of the log, and tells whether the address had a failure left.
func (s *Server) failed(ctx context.Context, ip, msg string) bool {
	ok := s.failures.take(ip)
	if log, silenced := s.failures.shouldLog(ip); log {
		slog.WarnContext(ctx, msg, "ip", ip, "not_logged", silenced)
	}
	return ok
}

// limitKeys answers 429 to a key that made too many requests.
func (s *Server) limitKeys(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var k apikey.Key
		if info := auth.TokenInfoFromContext(r.Context()); info != nil {
			k, _ = info.Extra[keyExtra].(apikey.Key)
		}
		if !s.allowKey(r.Context(), k) {
			tooMany(w, keyEvery)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// allowKey takes a token of a key, and logs the keys refused, once a
// minute per key.
func (s *Server) allowKey(ctx context.Context, k apikey.Key) bool {
	name := strconv.FormatInt(k.ID, 10)
	if s.keys.take(name) {
		return true
	}
	if log, silenced := s.keys.shouldLog(name); log {
		slog.WarnContext(ctx, "mcp request refused: too many requests", "key", k.ID, "user", k.UserID, "not_logged", silenced)
	}
	return false
}

func tooMany(w http.ResponseWriter, retry time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(retry/time.Second))))
	http.Error(w, "too many requests: slow down", http.StatusTooManyRequests)
}
