package mcpserver

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/db"
	"github.com/Aohzan/kartenn/internal/secret"
	"github.com/Aohzan/kartenn/internal/wallet"
)

// The codes of the tests, made up: none may appear in a result, an error
// or a log line.
const (
	testNumber  = "6035 1234 5678 9012 345"
	testJoined  = "60351234567890123" + "45"
	testPIN     = "8461"
	testBarcode = "BARCODE-VALUE-77"
)

// fixture is an MCP server on a test database, with a settable clock and
// the log of the instance in a buffer.
type fixture struct {
	t       *testing.T
	db      *sql.DB
	keys    *apikey.Store
	cards   *card.Store
	wallets *wallet.Store
	catalog *catalog.Store
	srv     *httptest.Server
	handler http.Handler
	server  *Server

	mu   sync.Mutex
	now  time.Time
	logs *syncBuffer
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

var base = &url.URL{Scheme: "https", Host: "kartenn.example.org"}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	database, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "kartenn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	keyring, err := secret.NewKeyring([]byte("kartenn-test-key-0123456789abcde"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, db: database, now: time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC), logs: &syncBuffer{}}
	f.keys = apikey.NewStore(database, f.clock)
	f.cards = card.NewStore(database, keyring, f.clock).WithFiles(filepath.Join(t.TempDir(), "attachments"))
	f.wallets = wallet.NewStore(database, f.clock)
	f.catalog = catalog.NewStore(database, f.clock)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	s, err := New(Options{
		Version: "test", BaseURL: base, Keys: f.keys, Wallets: f.wallets, Cards: f.cards, Catalog: f.catalog,
		TimeZone: time.UTC, Now: f.clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.server = s
	f.handler = s.Handler()
	f.srv = httptest.NewServer(f.handler)
	t.Cleanup(f.srv.Close)
	return f
}

// user creates a user and returns their id and personal wallet.
func (f *fixture) user(name string) (id, personal int64) {
	f.t.Helper()
	ctx := f.t.Context()
	if err := f.db.QueryRowContext(ctx, "INSERT INTO users (name, email, oidc_issuer, oidc_sub) VALUES ($1, $2, $3, $4) RETURNING id",
		name, strings.ToLower(name)+"@example.org", "https://auth.example.org", name).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	if err := f.wallets.EnsurePersonal(ctx, id); err != nil {
		f.t.Fatal(err)
	}
	ws, err := f.wallets.List(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return id, ws[0].ID
}

// key creates an API key of the user and returns its full value.
func (f *fixture) key(userID int64, write bool) string {
	f.t.Helper()
	_, raw, err := f.keys.Create(f.t.Context(), userID, "test", write)
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}

type bearer struct{ key string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.key)
	return http.DefaultTransport.RoundTrip(r)
}

// session connects an MCP client with the key.
func (f *fixture) session(key string) *mcp.ClientSession {
	f.t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(f.t.Context(), &mcp.StreamableClientTransport{
		Endpoint: f.srv.URL + Path, HTTPClient: &http.Client{Transport: bearer{key}}, MaxRetries: -1,
	}, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call calls a tool and returns the text of its result and whether it is
// an error. Every text is checked for the codes of the tests.
func (f *fixture) call(cs *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
	f.t.Helper()
	res, err := cs.CallTool(f.t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		f.t.Fatalf("%s: %v", tool, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	text := b.String()
	noCodes(f.t, tool+" result", text)
	return text, res.IsError
}

// ok calls a tool that must succeed and decodes its JSON result.
func (f *fixture) ok(cs *mcp.ClientSession, tool string, args map[string]any) map[string]any {
	f.t.Helper()
	text, isErr := f.call(cs, tool, args)
	if isErr {
		f.t.Fatalf("%s failed: %s", tool, text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		f.t.Fatalf("%s: %v\n%s", tool, err, text)
	}
	return out
}

// fail calls a tool that must fail and returns its error text.
func (f *fixture) fail(cs *mcp.ClientSession, tool string, args map[string]any) string {
	f.t.Helper()
	text, isErr := f.call(cs, tool, args)
	if !isErr {
		f.t.Fatalf("%s succeeded: %s", tool, text)
	}
	return text
}

// noCodes checks that a text holds none of the codes of the tests, whole.
func noCodes(t *testing.T, where, text string) {
	t.Helper()
	for _, code := range []string{testNumber, testJoined, testPIN, testBarcode, "6035123456789012"} {
		if strings.Contains(text, code) {
			t.Errorf("%s holds the code %q:\n%s", where, code, text)
		}
	}
}

// checkLogs checks that the log of the instance and api_call_log hold no
// code.
func (f *fixture) checkLogs() {
	f.t.Helper()
	noCodes(f.t, "the log", f.logs.String())
	rows, err := f.db.QueryContext(f.t.Context(), "SELECT tool, outcome, error FROM api_call_log")
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tool, outcome, text string
		if err := rows.Scan(&tool, &outcome, &text); err != nil {
			f.t.Fatal(err)
		}
		noCodes(f.t, "api_call_log", tool+" "+outcome+" "+text)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
}

// lastCall returns the latest call of api_call_log.
func (f *fixture) lastCall() (tool, outcome string, cardID int64) {
	f.t.Helper()
	var id sql.NullInt64
	if err := f.db.QueryRowContext(f.t.Context(), "SELECT tool, outcome, card_id FROM api_call_log ORDER BY id DESC LIMIT 1").
		Scan(&tool, &outcome, &id); err != nil {
		f.t.Fatal(err)
	}
	return tool, outcome, id.Int64
}

// giftArgs are the arguments of create_card for a gift card with codes.
func giftArgs() map[string]any {
	return map[string]any{
		"kind": "gift", "brand": "Ikea", "face_value": "50", "price_paid": "46.50", "expires_on": "2027-11-04",
		"number": testNumber, "pin": testPIN, "barcode_format": "code128", "barcode_value": testBarcode,
		"notes": "Valid in stores only",
	}
}

func createdCard(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	if out["created"] != true {
		t.Fatalf("not created: %v", out)
	}
	return out["card"].(map[string]any)
}

func cardID(c map[string]any) int64 { return int64(c["id"].(float64)) }
