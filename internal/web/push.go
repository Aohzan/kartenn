package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"sync"
	"time"

	"github.com/Aohzan/kartenn/internal/notify"
	"github.com/Aohzan/kartenn/internal/webpush"
)

// maxPushRequest bounds the body of the push requests: an endpoint, two
// keys and a language.
const maxPushRequest = 8 << 10

// pushTestsPerHour is how many test notifications a user may send in an
// hour: each makes the server post to the push service of their choice.
const pushTestsPerHour = 5

// vapidKey is the VAPID public key of the instance, empty without Web Push.
func (s *Server) vapidKey() string {
	if s.opts.Push == nil {
		return ""
	}
	return s.opts.Push.PublicKey()
}

// limiter allows each key at most n events in a sliding window.
type limiter struct {
	n      int
	window time.Duration
	now    func() time.Time
	mu     sync.Mutex
	events map[int64][]time.Time
}

func newLimiter(n int, window time.Duration, now func() time.Time) *limiter {
	return &limiter{n: n, window: window, now: now, events: map[int64][]time.Time{}}
}

// allow records an event of key and tells whether it is within the limit.
func (l *limiter) allow(key int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	// Drop the expired events of every key: the map stays small.
	for k, times := range l.events {
		i := 0
		for i < len(times) && now.Sub(times[i]) >= l.window {
			i++
		}
		if i == len(times) {
			delete(l.events, k)
		} else {
			l.events[k] = times[i:]
		}
	}
	if len(l.events[key]) >= l.n {
		return false
	}
	l.events[key] = append(l.events[key], now)
	return true
}

// pushRequest is the body of the push requests of js/push.js and sw.js:
// PushSubscription.toJSON(), and the language of the pages.
type pushRequest struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	Lang string `json:"lang"`
}

// pushError answers a push request of a script with a status and no page.
func pushError(w http.ResponseWriter, status int) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, http.StatusText(status), status)
}

// readPush reads the JSON body of a push request. It answers the error
// itself and returns false when the request cannot be served.
func (s *Server) readPush(w http.ResponseWriter, r *http.Request) (pushRequest, bool) {
	var req pushRequest
	if s.opts.Push == nil {
		pushError(w, http.StatusServiceUnavailable)
		return req, false
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		pushError(w, http.StatusUnsupportedMediaType)
		return req, false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPushRequest))
	if err := dec.Decode(&req); err != nil || req.Endpoint == "" {
		pushError(w, http.StatusBadRequest)
		return req, false
	}
	return req, true
}

// subscribePush serves POST /push/subscriptions: records the subscription
// of the device for the user and their session, or moves it to them.
func (s *Server) subscribePush(w http.ResponseWriter, r *http.Request) {
	req, ok := s.readPush(w, r)
	if !ok {
		return
	}
	user := userFrom(r.Context())
	sub, err := webpush.ParseSubscription(req.Endpoint, req.Keys.P256DH, req.Keys.Auth)
	if err != nil {
		pushError(w, http.StatusBadRequest)
		return
	}
	id, err := s.opts.Push.Store().Subscribe(r.Context(), user.ID, sessionFrom(r.Context()), sub, req.Lang, r.UserAgent())
	if err != nil {
		slog.ErrorContext(r.Context(), "push subscribe", "user", user.ID, "error", err)
		pushError(w, http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "push device subscribed", "user", user.ID, "device", id)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// unsubscribePush serves POST /push/subscriptions/delete: deletes the
// device of the user with the endpoint; 404 when the user has none.
func (s *Server) unsubscribePush(w http.ResponseWriter, r *http.Request) {
	req, ok := s.readPush(w, r)
	if !ok {
		return
	}
	user := userFrom(r.Context())
	id, err := s.opts.Push.Store().Unsubscribe(r.Context(), user.ID, req.Endpoint)
	if errors.Is(err, notify.ErrNotFound) {
		pushError(w, http.StatusNotFound)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "push unsubscribe", "user", user.ID, "error", err)
		pushError(w, http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "push device unsubscribed", "user", user.ID, "device", id)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// testPush serves POST /push/test: sends a test notification to the device
// of the user with the endpoint; 404 when the user has none, 410 when the
// push service no longer knows it (it is deleted), 502 when the push
// service refused the message, 429 beyond pushTestsPerHour.
func (s *Server) testPush(w http.ResponseWriter, r *http.Request) {
	req, ok := s.readPush(w, r)
	if !ok {
		return
	}
	user := userFrom(r.Context())
	if !s.pushTests.allow(user.ID) {
		slog.WarnContext(r.Context(), "push test refused: too many", "user", user.ID)
		w.Header().Set("Retry-After", "3600")
		pushError(w, http.StatusTooManyRequests)
		return
	}
	d, err := s.opts.Push.Store().Device(r.Context(), user.ID, req.Endpoint)
	if errors.Is(err, notify.ErrNotFound) {
		pushError(w, http.StatusNotFound)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "push test", "user", user.ID, "error", err)
		pushError(w, http.StatusInternalServerError)
		return
	}
	l := s.locale(r)
	err = s.opts.Push.Send(r.Context(), d, notify.Notification{
		Title: l.T("app.name"), Body: l.T("push.test"), URL: "/settings", Tag: "test", Lang: l.Lang(),
	})
	switch {
	case errors.Is(err, webpush.ErrGone):
		pushError(w, http.StatusGone)
		return
	case err != nil:
		slog.WarnContext(r.Context(), "push test failed", "user", user.ID, "device", d.ID, "error", err)
		pushError(w, http.StatusBadGateway)
		return
	}
	slog.InfoContext(r.Context(), "push test sent", "user", user.ID, "device", d.ID)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
