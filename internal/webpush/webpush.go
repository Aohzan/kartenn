// Package webpush sends Web Push messages: the payload encrypted for the
// browser's subscription (RFC 8291, aes128gcm of RFC 8188), the request
// signed with the VAPID key of the application server (RFC 8292), posted to
// the push service of the browser (RFC 8030).
//
// It uses the standard library only: crypto/ecdh, crypto/hkdf and
// crypto/ecdsa cover what github.com/SherClockHolmes/webpush-go needs
// golang-jwt and x/crypto for.
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// MaxEndpoint bounds the length of an endpoint URL, in bytes.
	MaxEndpoint = 2048
	// recordSize is the size of the one record of a message: what every
	// push service accepts (RFC 8291, section 4).
	recordSize = 4096
	// pointSize is the size of an uncompressed P-256 point, a public key.
	pointSize = 65
	// headerSize is the size of the aes128gcm header: salt, record size,
	// key id length and the key id, the sender's public key.
	headerSize = 16 + 4 + 1 + pointSize
	// MaxPayload is the largest payload of a message, in bytes: the record
	// less its padding delimiter and authentication tag.
	MaxPayload = recordSize - headerSize - 1 - 16
	// authSize is the size of the authentication secret of a subscription.
	authSize = 16
	// vapidTTL is the validity of a VAPID token, at most 24 hours (RFC 8292).
	vapidTTL = 12 * time.Hour
)

var (
	// ErrGone means that the push service no longer knows the subscription
	// (404 or 410): the browser unsubscribed, or the subscription expired.
	// It must be deleted.
	ErrGone = errors.New("push subscription gone")
	// ErrInvalid means that a subscription is malformed.
	ErrInvalid = errors.New("invalid push subscription")
)

// StatusError is the answer of a push service that refused a message for
// another reason than a gone subscription.
type StatusError struct {
	Code int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("push service answered %d %s", e.Code, http.StatusText(e.Code))
}

// Key is the VAPID key pair of the application server, on P-256.
type Key struct {
	priv *ecdsa.PrivateKey
	// public is the uncompressed public point, the applicationServerKey of
	// the browsers.
	public []byte
}

// GenerateKey returns a new VAPID key pair.
func GenerateKey() (*Key, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return newKey(priv)
}

// ParseKey reads a private key of Key.Bytes.
func ParseKey(raw []byte) (*Key, error) {
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return nil, fmt.Errorf("vapid key: %w", err)
	}
	return newKey(priv)
}

func newKey(priv *ecdsa.PrivateKey) (*Key, error) {
	public, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, err
	}
	return &Key{priv: priv, public: public}, nil
}

// Bytes is the private key, the 32 bytes of its scalar: a secret.
func (k *Key) Bytes() []byte {
	b, _ := k.priv.Bytes() // a P-256 key always encodes
	return b
}

// PublicKey is the public key in base64url, the applicationServerKey of
// pushManager.subscribe.
func (k *Key) PublicKey() string {
	return base64.RawURLEncoding.EncodeToString(k.public)
}

// Authorization is the Authorization header of a message to endpoint: a
// JWT signed with the key, valid until exp, and the public key (RFC 8292).
// subject, a mailto: or https: URI, lets the push service contact the
// operator; it is left out when empty.
func (k *Key) Authorization(endpoint, subject string, exp time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub,omitempty"`
	}{origin(u), exp.Unix(), subject})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	input := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, k.priv, digest[:])
	if err != nil {
		return "", err
	}
	// JWS ES256 signatures are r and s on 32 bytes each (RFC 7518).
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + input + "." + enc.EncodeToString(sig) + ", k=" + k.PublicKey(), nil
}

// Subscription is the push subscription of a browser: where to post its
// messages, and the keys that encrypt them.
type Subscription struct {
	// Endpoint is the URL of the push service for this subscription: a
	// capability, never logged.
	Endpoint string
	// P256DH is the browser's public key, an uncompressed P-256 point.
	P256DH []byte
	// Auth is the authentication secret, 16 bytes.
	Auth []byte
}

// ParseSubscription checks the fields of PushSubscription.toJSON(): an
// https endpoint and the keys in base64url. Its errors never repeat a
// value.
func ParseSubscription(endpoint, p256dh, auth string) (Subscription, error) {
	if err := CheckEndpoint(endpoint); err != nil {
		return Subscription{}, err
	}
	pub, err := decode(p256dh)
	if err != nil {
		return Subscription{}, fmt.Errorf("%w: p256dh is not base64url", ErrInvalid)
	}
	secret, err := decode(auth)
	if err != nil {
		return Subscription{}, fmt.Errorf("%w: auth is not base64url", ErrInvalid)
	}
	sub := Subscription{Endpoint: endpoint, P256DH: pub, Auth: secret}
	if err := sub.Check(); err != nil {
		return Subscription{}, err
	}
	return sub, nil
}

// Check checks the keys of the subscription.
func (s Subscription) Check() error {
	if _, err := ecdh.P256().NewPublicKey(s.P256DH); err != nil {
		return fmt.Errorf("%w: p256dh is not a P-256 public key", ErrInvalid)
	}
	if len(s.Auth) != authSize {
		return fmt.Errorf("%w: auth has %d bytes, want %d", ErrInvalid, len(s.Auth), authSize)
	}
	return nil
}

// CheckEndpoint checks that an endpoint is the address of a push service:
// an absolute https URL on port 443, whose host is a name, not an IP
// address.
func CheckEndpoint(endpoint string) error {
	if len(endpoint) > MaxEndpoint {
		return fmt.Errorf("%w: the endpoint is longer than %d bytes", ErrInvalid, MaxEndpoint)
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%w: the endpoint is not an https URL", ErrInvalid)
	}
	if port := u.Port(); port != "" && port != "443" {
		return fmt.Errorf("%w: the endpoint is not on port 443", ErrInvalid)
	}
	if _, err := netip.ParseAddr(u.Hostname()); err == nil {
		return fmt.Errorf("%w: the endpoint's host is an IP address", ErrInvalid)
	}
	return nil
}

// origin is the serialized origin of a URL (RFC 6454): scheme and host in
// lower case, without the default port.
func origin(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == "" || scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		return scheme + "://" + host
	}
	return scheme + "://" + host + ":" + port
}

// decode reads base64url, with or without padding, as browsers send it.
func decode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// Encrypt encrypts a payload for a subscription (RFC 8291): one aes128gcm
// record under a key agreed between a new key pair of the sender and the
// browser's key, and the browser's authentication secret.
func Encrypt(sub Subscription, payload []byte) ([]byte, error) {
	if len(payload) > MaxPayload {
		return nil, fmt.Errorf("payload of %d bytes, at most %d", len(payload), MaxPayload)
	}
	sender, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // never fails
	return encrypt(sub, payload, sender, salt)
}

// derive derives length bytes of a secret and a salt for an info, with
// HKDF-SHA-256.
func derive(secret, salt []byte, info string, length int) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, salt, info, length)
}

func encrypt(sub Subscription, payload []byte, sender *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	browser, err := ecdh.P256().NewPublicKey(sub.P256DH)
	if err != nil {
		return nil, fmt.Errorf("%w: p256dh is not a P-256 public key", ErrInvalid)
	}
	if len(sub.Auth) != authSize {
		return nil, fmt.Errorf("%w: auth has %d bytes, want %d", ErrInvalid, len(sub.Auth), authSize)
	}
	shared, err := sender.ECDH(browser)
	if err != nil {
		return nil, err
	}
	senderPublic := sender.PublicKey().Bytes()
	// key_info = "WebPush: info" || 0x00 || ua_public || as_public
	info := "WebPush: info\x00" + string(sub.P256DH) + string(senderPublic)
	ikm, err := derive(shared, sub.Auth, info, 32)
	if err != nil {
		return nil, err
	}
	cek, err := derive(ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := derive(ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Grow(headerSize + len(payload) + 1 + gcm.Overhead())
	out.Write(salt)
	_ = binary.Write(&out, binary.BigEndian, uint32(recordSize))
	out.WriteByte(pointSize)
	out.Write(senderPublic)
	// The last (and only) record ends with the delimiter 0x02, no padding.
	plain := append(append(make([]byte, 0, len(payload)+1), payload...), 2)
	return gcm.Seal(out.Bytes(), nonce, plain, nil), nil
}

// Urgency of a message (RFC 8030, section 5.3).
type Urgency string

// Urgencies of the messages.
const (
	VeryLow Urgency = "very-low"
	Low     Urgency = "low"
	Normal  Urgency = "normal"
	High    Urgency = "high"
)

// Message is a payload and its delivery options.
type Message struct {
	Payload []byte
	// TTL is how long the push service keeps the message for a browser
	// that is offline; 0 delivers now or never.
	TTL time.Duration
	// Urgency is Normal when empty.
	Urgency Urgency
	// Topic replaces a message of the same topic still waiting at the push
	// service: at most 32 characters of base64url, none when empty.
	Topic string
}

// Client posts messages to push services.
type Client struct {
	// Key signs the requests.
	Key *Key
	// Subject is a mailto: or https: URI where the push services can
	// contact the operator, none when empty.
	Subject string
	// HTTP posts the messages; nil for PublicClient.
	HTTP *http.Client
	// Now is the clock, time.Now when nil.
	Now func() time.Time
}

// Send encrypts a message for a subscription and posts it to its push
// service. It returns ErrGone when the subscription no longer exists, and
// a *StatusError when the push service refuses the message.
func (c *Client) Send(ctx context.Context, sub Subscription, msg Message) error {
	if err := CheckEndpoint(sub.Endpoint); err != nil {
		return err
	}
	body, err := Encrypt(sub, msg.Payload)
	if err != nil {
		return err
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	auth, err := c.Key.Authorization(sub.Endpoint, c.Subject, now().Add(vapidTTL))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	urgency := msg.Urgency
	if urgency == "" {
		urgency = Normal
	}
	h := req.Header
	h.Set("Authorization", auth)
	h.Set("Content-Encoding", "aes128gcm")
	h.Set("Content-Type", "application/octet-stream")
	h.Set("TTL", strconv.Itoa(int(msg.TTL.Seconds())))
	h.Set("Urgency", string(urgency))
	if msg.Topic != "" {
		h.Set("Topic", msg.Topic)
	}
	client := c.HTTP
	if client == nil {
		client = PublicClient
	}
	// The endpoint was checked: an https URL, posted to through a client
	// that refuses the addresses of the local network.
	resp, err := client.Do(req) //nolint:gosec // G704: see above
	if err != nil {
		// Without the URL, a capability that must stay out of the logs.
		if uerr, ok := errors.AsType[*url.Error](err); ok {
			err = uerr.Err
		}
		return fmt.Errorf("post to the push service: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrGone
	default:
		return &StatusError{Code: resp.StatusCode}
	}
}

// PublicClient posts to public addresses only: an endpoint comes from a
// browser, and must not make the server reach its own network. It ignores
// the proxy settings of the environment, whose address would be checked
// instead of the push service's.
var PublicClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: 10 * time.Second,
			Control: publicOnly,
		}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConns:        10,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   true,
	},
	// A push service answers; it does not redirect.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// nat64 is the well-known prefix of NAT64 (RFC 6052): its addresses reach
// the IPv4 address in their last 4 bytes, which is checked instead.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

// specialPurpose are the ranges of the IANA special-purpose registries
// that netip does not flag, those that embed or translate an IPv4 address
// (local NAT64, 6to4, Teredo, IPv4-compatible), which could reach a
// private one, and the deprecated site-local and documentation ranges.
var specialPurpose = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"), // Teredo and IETF protocol assignments
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("fec0::/10"),
}

// publicOnly refuses to connect to an address that is not public: loopback,
// private, link-local, multicast, unspecified or of a special purpose. It
// runs after the name resolution, so a name that resolves to such an
// address is refused too.
func publicOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	ip = ip.Unmap()
	if nat64.Contains(ip) {
		b := ip.As16()
		ip = netip.AddrFrom4([4]byte(b[12:]))
	}
	public := ip.IsGlobalUnicast() && !ip.IsPrivate()
	for _, p := range specialPurpose {
		public = public && !p.Contains(ip)
	}
	if !public {
		return fmt.Errorf("push service at a non-public address %s", ip)
	}
	return nil
}
