package sign

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"testing"
	"time"
)

func TestSignMatchesDocumentedAlgorithm(t *testing.T) {
	key := []byte("0123456789abcdef")
	got := Sign(key, "GET", "/abc", 1700000000)

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("v1|GET|/abc|1700000000"))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	if got != want {
		t.Fatalf("Sign = %q, want %q", got, want)
	}
	if len(got) != 43 {
		t.Fatalf("signature length = %d, want 43", len(got))
	}
}

func TestVerifyChecksMethodPathAndExpiry(t *testing.T) {
	s := New([]byte("0123456789abcdef"))
	expires := time.Now().Add(time.Minute).Unix()
	sig := Sign([]byte("0123456789abcdef"), "GET", "/abc", expires)

	if !s.Verify("GET", "/abc", sig, expires) {
		t.Fatal("valid signature rejected")
	}
	for _, c := range []struct {
		method, path, sig string
		expires           int64
	}{
		{"PUT", "/abc", sig, expires},
		{"GET", "/abd", sig, expires},
		{"GET", "/abc", sig + "=", expires},
		{"GET", "/abc", sig[:10] + "x" + sig[11:], expires},
		{"GET", "/abc", sig, expires + 1},
		{"GET", "/abc", sig, time.Now().Add(-time.Second).Unix()},
	} {
		if s.Verify(c.method, c.path, c.sig, c.expires) {
			t.Errorf("Verify(%q, %q, %q, %d) = true, want false", c.method, c.path, c.sig, c.expires)
		}
	}
}
