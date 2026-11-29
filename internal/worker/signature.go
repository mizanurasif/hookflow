package worker

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// Sign returns the value for the X-HookFlow-Signature header:
//
//	"sha256=" + hex( HMAC-SHA256(secret, timestamp + "." + body) )
//
// The receiver knows the same secret, so it can run Sign itself and compare.
// If both match, the request really came from HookFlow and the body was not changed.
// The timestamp is part of the signed text, so an old request can't be replayed
// with a new timestamp.
func Sign(secret, timestamp string, body []byte) string {
	// HMAC = a hash that needs a secret key. Without the secret, nobody can make it.
	mac := hmac.New(sha256.New, []byte(secret))

	// Feed in the text to sign: timestamp, a dot, then the body.
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)

	// Sum gives the raw bytes; hex turns them into readable text like "3f2a9c...".
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
