package worker

import "testing"

func TestSign(t *testing.T) {
	const (
		secret = "whsec_test"
		ts     = "1700000000"
	)
	body := []byte(`{"order_id":"ORD-1"}`)

	// Known answer, made outside Go with:
	//   printf '%s' '1700000000.{"order_id":"ORD-1"}' | openssl dgst -sha256 -hmac 'whsec_test'
	// This proves Sign uses the exact format: HMAC(secret, timestamp + "." + body).
	t.Run("matches known value", func(t *testing.T) {
		want := "sha256=bb259d706a37a389b73f423ddd1676708568b48438e8e75fb4a144b59cbbd5c2"
		if got := Sign(secret, ts, body); got != want {
			t.Errorf("Sign() = %s, want %s", got, want)
		}
	})

	t.Run("same input gives same signature", func(t *testing.T) {
		if Sign(secret, ts, body) != Sign(secret, ts, body) {
			t.Error("signature changed for the same input")
		}
	})

	// Changing any one input must change the signature.
	base := Sign(secret, ts, body)
	tests := []struct {
		name   string
		secret string
		ts     string
		body   []byte
	}{
		{"different secret", "whsec_other", ts, body},
		{"different timestamp", secret, "1700000001", body},
		{"different body", secret, ts, []byte(`{"order_id":"ORD-2"}`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if Sign(tt.secret, tt.ts, tt.body) == base {
				t.Error("signature did not change")
			}
		})
	}
}
