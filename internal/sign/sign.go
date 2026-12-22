// Package sign implements the temporary URL signature scheme used by the content service.
package sign

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"time"
)

// Signer verifies v1 content URLs. The key is the raw signing key bytes.
type Signer struct {
	key []byte
	now func() time.Time
}

// New returns a Signer using the given raw key.
func New(key []byte) *Signer {
	return &Signer{key: key, now: time.Now}
}

// Verify checks that sign is the HMAC of "v1|method|path|expires" and that expires
// is still in the future. Any malformed or missing component simply fails verification.
func (s *Signer) Verify(method, path, sign string, expires int64) bool {
	if s.now().Unix() >= expires {
		return false
	}
	expected := Sign(s.key, method, path, expires)
	return subtle.ConstantTimeCompare([]byte(expected), []byte(sign)) == 1
}

// Sign computes the unpadded base64url HMAC-SHA256 over "v1|method|path|expires".
func Sign(key []byte, method, path string, expires int64) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("v1|" + method + "|" + path + "|" + strconv.FormatInt(expires, 10)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// String returns a compact description useful in errors.
func (s *Signer) String() string {
	return fmt.Sprintf("signer(key=%d bytes)", len(s.key))
}
