package secret

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func newKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, KeySize)
	_, _ = rand.Read(k)
	return k
}

func TestSealAndOpen(t *testing.T) {
	kr, err := NewKeyring(newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("6000 1234 5678")
	ct := kr.Seal("card.number", plain)
	if bytes.Contains(ct, plain) || len(ct) != len(plain)+Overhead {
		t.Fatalf("ciphertext %x", ct)
	}
	if id, _ := KeyOf(ct); id != kr.Current() {
		t.Errorf("key id %s, want %s", id, kr.Current())
	}
	got, err := kr.Open("card.number", ct)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("Open = %q, %v", got, err)
	}
	if again := kr.Seal("card.number", plain); bytes.Equal(again, ct) {
		t.Error("two seals of the same plaintext are equal: the nonce is not random")
	}
	// Empty plaintexts seal too.
	if got, err := kr.Open("card.pin", kr.Seal("card.pin", nil)); err != nil || len(got) != 0 {
		t.Errorf("empty: %q, %v", got, err)
	}
}

func TestOpenRefusesOtherPurposesAndAlterations(t *testing.T) {
	kr, _ := NewKeyring(newKey(t))
	ct := kr.Seal("card.number", []byte("1234"))
	if _, err := kr.Open("card.pin", ct); !errors.Is(err, ErrCorrupt) {
		t.Errorf("other purpose: %v, want ErrCorrupt", err)
	}
	altered := bytes.Clone(ct)
	altered[len(altered)-1] ^= 1
	if _, err := kr.Open("card.number", altered); !errors.Is(err, ErrCorrupt) {
		t.Errorf("altered: %v, want ErrCorrupt", err)
	}
	for _, short := range [][]byte{nil, ct[:2], ct[:Overhead-1]} {
		if _, err := kr.Open("card.number", short); !errors.Is(err, ErrCorrupt) {
			t.Errorf("truncated to %d bytes: %v, want ErrCorrupt", len(short), err)
		}
	}
}

func TestRotation(t *testing.T) {
	oldKey, newKey := newKey(t), newKey(t)
	before, _ := NewKeyring(oldKey)
	ct := before.Seal("card.pin", []byte("0042"))

	after, err := NewKeyring(newKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := after.Open("card.pin", ct); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("without the old key: %v, want ErrUnknownKey", err)
	}
	both, err := NewKeyring(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := both.Open("card.pin", ct); err != nil || string(got) != "0042" {
		t.Errorf("with the old key: %q, %v", got, err)
	}
	if id, _ := KeyOf(both.Seal("card.pin", nil)); id != after.Current() || id == before.Current() {
		t.Error("the keyring does not seal with its first key")
	}
	if !both.Knows(before.Current()) || after.Knows(before.Current()) {
		t.Error("Knows")
	}
	if _, err := NewKeyring(oldKey, oldKey); err == nil {
		t.Error("the same key twice: want an error")
	}
}

func TestMAC(t *testing.T) {
	k1, k2 := newKey(t), newKey(t)
	a, _ := NewKeyring(k1)
	b, _ := NewKeyring(k1, k2)
	c, _ := NewKeyring(k2, k1)
	if !bytes.Equal(a.MAC([]byte("x")), b.MAC([]byte("x"))) {
		t.Error("the same current key gives different MACs")
	}
	if bytes.Equal(a.MAC([]byte("x")), c.MAC([]byte("x"))) || bytes.Equal(a.MAC([]byte("x")), a.MAC([]byte("y"))) {
		t.Error("MACs collide")
	}
}

func TestParseKey(t *testing.T) {
	k := newKey(t)
	got, err := ParseKey(base64.StdEncoding.EncodeToString(k))
	if err != nil || !bytes.Equal(got, k) {
		t.Fatalf("ParseKey = %x, %v", got, err)
	}
	for _, bad := range []string{
		"",
		base64.StdEncoding.EncodeToString(k[:16]),
		base64.URLEncoding.EncodeToString(append(k, 0xfb, 0xff)),
		base64.RawStdEncoding.EncodeToString(k),
		"not base64 at all!",
	} {
		_, err := ParseKey(bad)
		if err == nil {
			t.Errorf("ParseKey(%q): want an error", bad)
			continue
		}
		if bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("the error repeats the value: %v", err)
		}
	}
}
