package secret_test

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/million-chat/mc/internal/secret"
)

func testKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func TestBox_RoundTrip(t *testing.T) {
	box, err := secret.NewBox(testKey(1))
	if err != nil {
		t.Fatal(err)
	}
	ct := box.Seal([]byte("IGQ-token-value"))
	if bytes.Contains(ct, []byte("IGQ-token-value")) {
		t.Fatal("ciphertext contains the plaintext")
	}
	got, err := box.Open(ct)
	if err != nil || string(got) != "IGQ-token-value" {
		t.Fatalf("Open = %q, %v", got, err)
	}
}

func TestBox_TamperFails(t *testing.T) {
	box, _ := secret.NewBox(testKey(1))
	ct := box.Seal([]byte("tok"))
	for _, i := range []int{0, len(ct) / 2, len(ct) - 1} {
		bad := append([]byte(nil), ct...)
		bad[i] ^= 0x01
		if _, err := box.Open(bad); err == nil {
			t.Errorf("flipped byte %d: Open succeeded", i)
		}
	}
	if _, err := box.Open([]byte("short")); err == nil {
		t.Error("short input: Open succeeded")
	}
}

func TestBox_NonceUnique(t *testing.T) {
	box, _ := secret.NewBox(testKey(1))
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		n := string(box.Seal([]byte("same"))[:12])
		if seen[n] {
			t.Fatalf("nonce repeated at seal %d", i)
		}
		seen[n] = true
	}
}

func TestNewBox_WrongKeyLength(t *testing.T) {
	if _, err := secret.NewBox(make([]byte, 16)); err == nil {
		t.Fatal("16-byte key accepted")
	}
}

func TestParseKey_WrongLength(t *testing.T) {
	short := base64.StdEncoding.EncodeToString([]byte("sixteen-byte-key"))
	for _, in := range []string{short, "!!not base64!!"} {
		_, err := secret.ParseKey(in)
		if err == nil {
			t.Fatalf("ParseKey(%q) succeeded", in)
		}
		if strings.Contains(err.Error(), in) {
			t.Errorf("error echoes the value: %v", err)
		}
	}
	k, err := secret.ParseKey(base64.StdEncoding.EncodeToString(testKey(7)))
	if err != nil || !bytes.Equal(k, testKey(7)) {
		t.Fatalf("valid key: %v", err)
	}
}
