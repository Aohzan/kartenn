// Package webpushtest fakes the two ends of Web Push for the tests: the
// browsers, which decrypt their messages (RFC 8291), and their push
// service, an https server that records what it receives.
package webpushtest

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Browser holds the keys of a push subscription.
type Browser struct {
	priv *ecdh.PrivateKey
	// Auth is the authentication secret of the subscription.
	Auth []byte
}

// NewBrowser returns a browser with new keys.
func NewBrowser() *Browser {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	b := &Browser{priv: priv, Auth: make([]byte, 16)}
	_, _ = rand.Read(b.Auth)
	return b
}

// P256DH is the public key of the subscription.
func (b *Browser) P256DH() []byte { return b.priv.PublicKey().Bytes() }

// Decrypt opens the body of a message, one aes128gcm record (RFC 8291,
// section 3.4).
func (b *Browser) Decrypt(body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("short body")
	}
	salt, rs, idLen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != 4096 || idLen != 65 || len(body) < 21+idLen {
		return nil, fmt.Errorf("record size %d, key id of %d bytes", rs, idLen)
	}
	senderPublic := body[21 : 21+idLen]
	sender, err := ecdh.P256().NewPublicKey(senderPublic)
	if err != nil {
		return nil, err
	}
	shared, err := b.priv.ECDH(sender)
	if err != nil {
		return nil, err
	}
	info := "WebPush: info\x00" + string(b.P256DH()) + string(senderPublic)
	ikm, err := hkdf.Key(sha256.New, shared, b.Auth, info, 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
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
	plain, err := gcm.Open(nil, nonce, body[21+idLen:], nil)
	if err != nil {
		return nil, err
	}
	if len(plain) == 0 || plain[len(plain)-1] != 2 {
		return nil, errors.New("the record does not end with the delimiter of the last record")
	}
	return plain[:len(plain)-1], nil
}

// Message is a message received by the push service.
type Message struct {
	// Path is the path of the endpoint it was posted to.
	Path   string
	Header http.Header
	// Payload is the decrypted payload, nil when Err tells why not.
	Payload []byte
	Err     error
}

// Host is the host of the endpoints of a Service, which its Client sends
// to the local server.
const Host = "push.example.com"

// Service is a push service: it decrypts the messages for the browsers
// subscribed at its endpoints, https://Host/<path>, and answers the status
// set for their path, 201 by default.
type Service struct {
	srv      *httptest.Server
	mu       sync.Mutex
	browsers map[string]*Browser
	status   map[string]int
	held     map[string]chan struct{}
	messages []Message
}

// NewService starts a push service, stopped at the end of the test.
func NewService(t testing.TB) *Service {
	t.Helper()
	s := &Service{browsers: map[string]*Browser{}, status: map[string]int{}, held: map[string]chan struct{}{}}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *Service) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	s.mu.Lock()
	held := s.held[r.URL.Path]
	s.mu.Unlock()
	if held != nil {
		select {
		case <-held:
		case <-r.Context().Done():
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := Message{Path: r.URL.Path, Header: r.Header.Clone(), Err: err}
	if b := s.browsers[r.URL.Path]; b == nil {
		m.Err = errors.Join(m.Err, errors.New("no browser at this endpoint"))
	} else if err == nil {
		m.Payload, m.Err = b.Decrypt(body)
	}
	s.messages = append(s.messages, m)
	if code := s.status[r.URL.Path]; code != 0 {
		w.WriteHeader(code)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// Client posts to the service: whatever the host of the URL, it connects
// to the local server and trusts its certificate.
func (s *Service) Client() *http.Client {
	tr := s.srv.Client().Transport.(*http.Transport).Clone()
	addr := s.srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	// A name of the certificate of httptest.
	tr.TLSClientConfig.ServerName = "example.com"
	return &http.Client{Transport: tr}
}

// URL is the root of the endpoints, https://Host.
func (s *Service) URL() string { return "https://" + Host }

// Subscribe returns a new browser subscribed at path, and its endpoint.
func (s *Service) Subscribe(path string) (endpoint string, b *Browser) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b = NewBrowser()
	s.browsers[path] = b
	return s.URL() + path, b
}

// Hold keeps the messages posted to path waiting, until the returned
// function is called or the sender gives up.
func (s *Service) Hold(path string) (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := make(chan struct{})
	s.held[path] = ch
	return sync.OnceFunc(func() {
		s.mu.Lock()
		delete(s.held, path)
		s.mu.Unlock()
		close(ch)
	})
}

// SetStatus sets the answer to the messages posted to path.
func (s *Service) SetStatus(path string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[path] = code
}

// Messages returns the messages received so far.
func (s *Service) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.messages...)
}
