// Package secret encrypts the card codes and attachments of Kartenn with
// AES-256-GCM, and computes the HMAC that finds duplicate card numbers
// without decrypting them.
//
// A master key of 32 bytes (KARTENN_ENCRYPTION_KEY) derives, with HKDF, an
// encryption key and a MAC key, and a key id. Every ciphertext starts with
// the key id of the key that sealed it:
//
//	key id (4 bytes) | nonce (12 bytes) | AES-256-GCM ciphertext and tag
//
// so that a Keyring holding the current key and older ones opens data
// sealed by any of them, and rotate-key finds what to seal again.
package secret

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

const (
	// KeySize is the size of a master key, in bytes.
	KeySize = 32
	// IDSize is the size of the key id that starts every ciphertext.
	IDSize = 4
	// Overhead is what sealing adds to a plaintext: key id, nonce and tag.
	Overhead = IDSize + nonceSize + tagSize

	nonceSize = 12
	tagSize   = 16
)

var (
	// ErrUnknownKey means that the ciphertext was sealed by a key that the
	// keyring does not hold.
	ErrUnknownKey = errors.New("sealed by an unknown encryption key")
	// ErrCorrupt means that the ciphertext is truncated, altered, or was
	// sealed for another purpose.
	ErrCorrupt = errors.New("corrupt ciphertext")
)

// ID is the id of a key, the first bytes of every ciphertext it seals.
type ID [IDSize]byte

// String is the id in hexadecimal, for logs.
func (id ID) String() string { return hex.EncodeToString(id[:]) }

type key struct {
	id   ID
	aead cipher.AEAD
	mac  []byte
}

// Keyring seals with its current key and opens with any of its keys.
type Keyring struct {
	current *key
	keys    map[ID]*key
}

// ParseKey decodes a master key in standard base64. The error never
// repeats the value.
func ParseKey(s string) ([]byte, error) {
	k, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, errors.New("not valid standard base64")
	}
	if len(k) != KeySize {
		return nil, fmt.Errorf("%d bytes, want %d", len(k), KeySize)
	}
	return k, nil
}

// NewKeyring returns a keyring that seals with current and also opens what
// the old keys sealed.
func NewKeyring(current []byte, old ...[]byte) (*Keyring, error) {
	kr := &Keyring{keys: map[ID]*key{}}
	for i, master := range append([][]byte{current}, old...) {
		k, err := derive(master)
		if err != nil {
			return nil, err
		}
		if _, dup := kr.keys[k.id]; dup {
			return nil, fmt.Errorf("key %d is given twice", i+1)
		}
		kr.keys[k.id] = k
		if i == 0 {
			kr.current = k
		}
	}
	return kr, nil
}

func derive(master []byte) (*key, error) {
	if len(master) != KeySize {
		return nil, fmt.Errorf("a key has %d bytes, want %d", len(master), KeySize)
	}
	enc, err := hkdf.Key(sha256.New, master, nil, "kartenn encryption", 32)
	if err != nil {
		return nil, err
	}
	mac, err := hkdf.Key(sha256.New, master, nil, "kartenn number hmac", 32)
	if err != nil {
		return nil, err
	}
	idBytes, err := hkdf.Key(sha256.New, master, nil, "kartenn key id", IDSize)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(enc)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &key{id: ID(idBytes), aead: aead, mac: mac}, nil
}

// Current is the id of the key that seals.
func (kr *Keyring) Current() ID { return kr.current.id }

// Seal encrypts plaintext for a purpose, such as "card.pin": a ciphertext
// opens only for the purpose it was sealed for.
func (kr *Keyring) Seal(purpose string, plaintext []byte) []byte {
	k := kr.current
	out := make([]byte, IDSize+nonceSize, Overhead+len(plaintext))
	copy(out, k.id[:])
	nonce := out[IDSize:]
	_, _ = rand.Read(nonce) // never fails
	return k.aead.Seal(out, nonce, plaintext, aad(k.id, purpose))
}

// Open decrypts a ciphertext of Seal sealed for the same purpose.
func (kr *Keyring) Open(purpose string, ciphertext []byte) ([]byte, error) {
	id, ok := KeyOf(ciphertext)
	if !ok || len(ciphertext) < Overhead {
		return nil, ErrCorrupt
	}
	k, ok := kr.keys[id]
	if !ok {
		return nil, fmt.Errorf("key %s: %w", id, ErrUnknownKey)
	}
	plain, err := k.aead.Open(nil, ciphertext[IDSize:IDSize+nonceSize], ciphertext[IDSize+nonceSize:], aad(id, purpose))
	if err != nil {
		return nil, ErrCorrupt
	}
	return plain, nil
}

// Knows tells whether the keyring holds the key of id.
func (kr *Keyring) Knows(id ID) bool {
	_, ok := kr.keys[id]
	return ok
}

// KeyOf returns the id of the key that sealed a ciphertext.
func KeyOf(ciphertext []byte) (ID, bool) {
	if len(ciphertext) < IDSize {
		return ID{}, false
	}
	return ID(ciphertext[:IDSize]), true
}

// MAC returns the HMAC-SHA256 of data under the current key.
func (kr *Keyring) MAC(data []byte) []byte {
	h := hmac.New(sha256.New, kr.current.mac)
	h.Write(data)
	return h.Sum(nil)
}

// aad binds a ciphertext to its key id and purpose.
func aad(id ID, purpose string) []byte {
	return bytes.Join([][]byte{[]byte("kartenn"), id[:], []byte(purpose)}, []byte{0})
}
