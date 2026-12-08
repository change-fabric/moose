package session_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// rawMAC is HMAC-SHA256 of p under the undiluted service secret.
func rawMAC(p string) string {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(p))
	return hex.EncodeToString(h.Sum(nil))
}
