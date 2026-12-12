package mcpserver

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// rpc posts a JSON-RPC request to Path with a bearer key, and returns the
// status and the headers of the answer.
func (f *fixture) rpc(key string) (int, http.Header) {
	f.t.Helper()
	req, _ := http.NewRequestWithContext(f.t.Context(), http.MethodPost, f.srv.URL+Path,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header
}

func TestKeysAreRateLimited(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	key, other := f.key(alice, true), f.key(alice, true)
	for i := range keyBurst {
		if status, _ := f.rpc(key); status != http.StatusOK {
			t.Fatalf("request %d: %d", i+1, status)
		}
	}
	status, header := f.rpc(key)
	if status != http.StatusTooManyRequests || header.Get("Retry-After") != "1" {
		t.Errorf("request beyond the burst: %d, Retry-After %q", status, header.Get("Retry-After"))
	}
	if status, _ := f.rpc(other); status != http.StatusOK {
		t.Errorf("another key: %d", status)
	}

	// The upload of a key that has no request left waits too, and its URL
	// stays usable.
	cs := f.session(other)
	id := cardID(createdCard(t, f.ok(cs, "create_card", giftArgs())))
	target := f.ok(cs, "prepare_attachment_upload", map[string]any{"card_id": id})["url"].(string)
	for i := 0; func() bool { status, _ := f.rpc(other); return status == http.StatusOK }(); i++ {
		if i > keyBurst {
			t.Fatal("the key is not limited")
		}
	}
	if status := f.rawPost(target); status != http.StatusTooManyRequests {
		t.Errorf("upload beyond the limit: %d", status)
	}
	f.advance(keyEvery)
	if status, _ := f.rpc(key); status != http.StatusOK {
		t.Errorf("a second later: %d", status)
	}
	if status, out := f.post(target, "file", "e-card.pdf", pdf); status != http.StatusCreated {
		t.Errorf("upload a second later: %d %v", status, out)
	}
	if n := strings.Count(f.logs.String(), "too many requests"); n != 2 {
		t.Errorf("%d log lines of refused requests, want one per key", n)
	}
}

// rawPost posts a PDF to an upload URL and returns the status.
func (f *fixture) rawPost(target string) int {
	f.t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		f.t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	w, _ := mw.CreateFormFile("file", "e-card.pdf")
	_, _ = w.Write(pdf)
	_ = mw.Close()
	req, _ := http.NewRequestWithContext(f.t.Context(), http.MethodPost, f.srv.URL+u.Path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestFailedAttemptsAreLimited(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	valid := f.key(alice, true)
	bad := "ktn_0badc0de_AAAAAAAAAAAAAAAAAAAAAAAAAA"
	for i := range failureBurst {
		if status, _ := f.rpc(bad); status != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i+1, status)
		}
	}
	status, header := f.rpc(bad)
	if status != http.StatusTooManyRequests || header.Get("Retry-After") != "3" || header.Get("WWW-Authenticate") != "" {
		t.Errorf("attempt beyond the burst: %d %v", status, header)
	}
	// A valid key of the same address is served.
	if status, _ := f.rpc(valid); status != http.StatusOK {
		t.Errorf("valid key: %d", status)
	}
	// Unknown upload URLs count as failures too.
	if status := f.rawPost(base.JoinPath(UploadPath + "AAAAAAAAAAAAAAAAAAAAAAAAAA").String()); status != http.StatusTooManyRequests {
		t.Errorf("unknown upload URL: %d", status)
	}
	f.advance(failureEvery)
	if status, _ := f.rpc(bad); status != http.StatusUnauthorized {
		t.Errorf("after %v: %d", failureEvery, status)
	}
	// One log line a minute, telling how many were not logged.
	logs := f.logs.String()
	if n := strings.Count(logs, "invalid api key"); n != 1 {
		t.Errorf("%d log lines of invalid keys in a minute, want 1", n)
	}
	f.advance(time.Minute)
	f.rpc(bad)
	if !strings.Contains(f.logs.String(), "not_logged=22") {
		t.Errorf("log without the count of the attempts not logged:\n%s", f.logs.String())
	}
	noCodes(t, "the log", f.logs.String())
	if strings.Contains(f.logs.String(), bad) || strings.Contains(f.logs.String(), valid) {
		t.Error("the log holds a key")
	}
}

func TestLimiterForgetsFullBuckets(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	l := newLimiter(2, time.Second, func() time.Time { return now })
	for i := range maxBuckets {
		l.take("ip" + strconv.Itoa(i))
	}
	if len(l.buckets) > maxBuckets {
		t.Errorf("%d buckets", len(l.buckets))
	}
	now = now.Add(time.Hour)
	l.take("new")
	if len(l.buckets) != 1 {
		t.Errorf("%d buckets after the sweep, want 1", len(l.buckets))
	}
}
