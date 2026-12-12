package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/webpush/webpushtest"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decode(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestEncryptRFC8291 checks the example of RFC 8291, appendix A.
func TestEncryptRFC8291(t *testing.T) {
	sender, err := ecdh.P256().NewPrivateKey(b64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	sub := Subscription{
		Endpoint: "https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV",
		P256DH:   b64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"),
		Auth:     b64(t, "BTBZMqHH6r4Tts7J_aSIgg"),
	}
	got, err := encrypt(sub, []byte("When I grow up, I want to be a watermelon"), sender, b64(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if enc := base64.RawURLEncoding.EncodeToString(got); enc != want {
		t.Errorf("body =\n%s\nwant\n%s", enc, want)
	}
}

// dialing returns a client of srv that connects to it whatever the host
// of the URL.
func dialing(srv *httptest.Server) *http.Client {
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	tr.TLSClientConfig.ServerName = "example.com"
	return &http.Client{Transport: tr}
}

// newBrowser returns a browser and its subscription at endpoint.
func newBrowser(endpoint string) (*webpushtest.Browser, Subscription) {
	b := webpushtest.NewBrowser()
	return b, Subscription{Endpoint: endpoint, P256DH: b.P256DH(), Auth: b.Auth}
}

// decrypt opens a body that must open.
func decrypt(t *testing.T, b *webpushtest.Browser, body []byte) []byte {
	t.Helper()
	plain, err := b.Decrypt(body)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	return plain
}

func TestEncryptDecrypts(t *testing.T) {
	b, sub := newBrowser("https://push.example.org/x")
	for _, payload := range [][]byte{{}, []byte(`{"title":"Fnac"}`), bytes.Repeat([]byte("x"), MaxPayload)} {
		body, err := Encrypt(sub, payload)
		if err != nil {
			t.Fatal(err)
		}
		if len(body) > recordSize {
			t.Errorf("body of %d bytes, more than a record", len(body))
		}
		if got := decrypt(t, b, body); !bytes.Equal(got, payload) {
			t.Errorf("decrypted %q, want %q", got, payload)
		}
	}
	if _, err := Encrypt(sub, make([]byte, MaxPayload+1)); err == nil {
		t.Error("a payload larger than a record was encrypted")
	}
}

func TestParseSubscription(t *testing.T) {
	_, sub := newBrowser("https://push.example.org/x")
	p256dh := base64.RawURLEncoding.EncodeToString(sub.P256DH)
	auth := base64.RawURLEncoding.EncodeToString(sub.Auth)
	got, err := ParseSubscription(sub.Endpoint, p256dh, auth+"==")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.P256DH, sub.P256DH) || !bytes.Equal(got.Auth, sub.Auth) {
		t.Error("keys decoded wrongly")
	}
	if _, err := ParseSubscription("https://push.example.org:443/x", p256dh, auth); err != nil {
		t.Errorf("port 443: %v", err)
	}
	bad := map[string][3]string{
		"http endpoint":     {"http://push.example.org/x", p256dh, auth},
		"relative endpoint": {"/push/x", p256dh, auth},
		"user in endpoint":  {"https://u:p@push.example.org/x", p256dh, auth},
		"long endpoint":     {"https://push.example.org/" + strings.Repeat("x", MaxEndpoint), p256dh, auth},
		"other port":        {"https://push.example.org:8443/x", p256dh, auth},
		"IPv4 host":         {"https://192.0.2.10/x", p256dh, auth},
		"IPv6 host":         {"https://[2001:db8::1]/x", p256dh, auth},
		"empty host":        {"https://:443/x", p256dh, auth},
		"p256dh not a key":  {sub.Endpoint, auth, auth},
		"p256dh not b64":    {sub.Endpoint, "!!", auth},
		"short auth":        {sub.Endpoint, p256dh, "AAAA"},
	}
	for name, in := range bad {
		_, err := ParseSubscription(in[0], in[1], in[2])
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
		if err != nil && (strings.Contains(err.Error(), in[1]) || strings.Contains(err.Error(), "push.example.org")) {
			t.Errorf("%s: the error repeats a value: %v", name, err)
		}
	}
}

func TestKeyRoundTrip(t *testing.T) {
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseKey(k.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if again.PublicKey() != k.PublicKey() {
		t.Error("the public key changed")
	}
	if pub := b64(t, k.PublicKey()); len(pub) != 65 || pub[0] != 4 {
		t.Errorf("public key of %d bytes, not an uncompressed point", len(pub))
	}
	if _, err := ParseKey([]byte("short")); err == nil {
		t.Error("a short key was parsed")
	}
}

// checkAuthorization verifies a VAPID header (RFC 8292) and returns its
// claims.
func checkAuthorization(t *testing.T, header string, k *Key) map[string]any {
	t.Helper()
	token, key, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	if !ok || !strings.HasPrefix(header, "vapid t=") {
		t.Fatalf("Authorization = %q", header)
	}
	if key != k.PublicKey() {
		t.Errorf("k = %s, want the public key", key)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token of %d parts", len(parts))
	}
	var head map[string]string
	if err := json.Unmarshal(b64(t, parts[0]), &head); err != nil || head["alg"] != "ES256" || head["typ"] != "JWT" {
		t.Errorf("header = %v (%v)", head, err)
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), b64(t, key))
	if err != nil {
		t.Fatal(err)
	}
	sig := b64(t, parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Error("the signature does not verify")
	}
	var claims map[string]any
	if err := json.Unmarshal(b64(t, parts[1]), &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

func TestAuthorization(t *testing.T) {
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Date(2026, 12, 12, 21, 0, 0, 0, time.UTC)
	h, err := k.Authorization("https://push.example.org:8443/send/abc?x=1", "https://kartenn.example.org", exp)
	if err != nil {
		t.Fatal(err)
	}
	claims := checkAuthorization(t, h, k)
	if claims["aud"] != "https://push.example.org:8443" || claims["sub"] != "https://kartenn.example.org" || claims["exp"] != float64(exp.Unix()) {
		t.Errorf("claims = %v", claims)
	}
	h, err = k.Authorization("https://push.example.org/send/abc", "", exp)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := checkAuthorization(t, h, k)["sub"]; ok {
		t.Error("an empty subject is in the claims")
	}
}

func TestSend(t *testing.T) {
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	status := http.StatusCreated
	var got *http.Request
	var body []byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	c := &Client{Key: k, Subject: "https://kartenn.example.org", HTTP: dialing(srv), Now: func() time.Time { return now }}
	// aud is the serialized origin: lower case, without the default port.
	b, sub := newBrowser("https://Push.Example.com:443/push/abc")

	msg := Message{Payload: []byte(`{"title":"Fnac"}`), TTL: 12 * time.Hour, Topic: "card-12"}
	if err := c.Send(t.Context(), sub, msg); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPost || got.URL.Path != "/push/abc" {
		t.Errorf("%s %s", got.Method, got.URL)
	}
	for name, want := range map[string]string{
		"Content-Encoding": "aes128gcm", "Content-Type": "application/octet-stream",
		"Ttl": "43200", "Urgency": "normal", "Topic": "card-12",
	} {
		if v := got.Header.Get(name); v != want {
			t.Errorf("%s = %q, want %q", name, v, want)
		}
	}
	claims := checkAuthorization(t, got.Header.Get("Authorization"), k)
	if claims["aud"] != "https://push.example.com" || claims["exp"] != float64(now.Add(vapidTTL).Unix()) {
		t.Errorf("claims = %v", claims)
	}
	if p := decrypt(t, b, body); string(p) != `{"title":"Fnac"}` {
		t.Errorf("payload = %q", p)
	}

	for code, want := range map[int]error{http.StatusNotFound: ErrGone, http.StatusGone: ErrGone} {
		status = code
		if err := c.Send(t.Context(), sub, msg); !errors.Is(err, want) {
			t.Errorf("%d: err = %v, want %v", code, err, want)
		}
	}
	for _, code := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusTooManyRequests, http.StatusBadGateway} {
		status = code
		var se *StatusError
		if err := c.Send(t.Context(), sub, msg); !errors.As(err, &se) || se.Code != code {
			t.Errorf("%d: err = %v", code, err)
		}
	}
	srv.Close()
	if err := c.Send(t.Context(), sub, msg); err == nil || strings.Contains(err.Error(), "/push/abc") || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("unreachable push service: err = %v, want an error without the endpoint", err)
	}
	sub.Endpoint = strings.Replace(sub.Endpoint, "https:", "http:", 1)
	if err := c.Send(t.Context(), sub, msg); !errors.Is(err, ErrInvalid) {
		t.Errorf("http endpoint: err = %v, want ErrInvalid", err)
	}
}

// TestPublicClientRefusesLocalAddresses checks that an endpoint cannot
// make the server reach its own network.
func TestPublicClientRefusesLocalAddresses(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the local server was reached")
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	_, sub := newBrowser("https://localhost/push")
	if err := (&Client{Key: k}).Send(t.Context(), sub, Message{}); err == nil || !strings.Contains(err.Error(), "non-public address") {
		t.Errorf("err = %v, want a refused address", err)
	}
	for addr, ok := range map[string]bool{
		"142.250.75.234:443": true, "[2a00:1450:4007:80f::200a]:443": true,
		"127.0.0.1:443": false, "[::1]:443": false, "10.1.2.3:443": false, "192.168.1.10:443": false,
		"172.16.0.1:443": false, "169.254.169.254:80": false, "100.64.0.1:443": false,
		"0.0.0.0:443": false, "[fd00::1]:443": false, "[fe80::1]:443": false, "[::ffff:127.0.0.1]:443": false,
		"0.1.2.3:443": false, "198.18.0.1:443": false, "240.0.0.1:443": false, "192.0.0.8:443": false,
		"[64:ff9b::a00:1]:443": false, "[2002:a00:1::1]:443": false, "[2001::1]:443": false, "[::10.0.0.1]:443": false,
		"[fec0::1]:443": false, "[3fff::1]:443": false, "[64:ff9b:1::1]:443": false,
		// NAT64 of a public IPv4 address.
		"[64:ff9b::8efa:4bea]:443": true,
	} {
		if err := publicOnly("tcp", addr, nil); (err == nil) != ok {
			t.Errorf("%s: err = %v", addr, err)
		}
	}
}
