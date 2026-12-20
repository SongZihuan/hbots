package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

const (
	SignatureHeader = "X-BotGate-Signature"
	TimestampHeader = "X-BotGate-Timestamp"
	DefaultMaxSkew  = 5 * time.Minute
)

// SignPayload returns the HMAC-SHA256 signature header value ("sha256=<hex>").
func SignPayload(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature validates a "sha256=<hex>" HMAC-SHA256 signature in constant time.
func VerifySignature(secret string, payload []byte, signature string) bool {
	rawSig, ok := strings.CutPrefix(strings.TrimSpace(signature), "sha256=")
	if secret == "" || !ok {
		return false
	}
	gotMAC, err := hex.DecodeString(rawSig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return hmac.Equal(gotMAC, mac.Sum(nil))
}

// SignRequest binds payload to a unix timestamp and returns header values.
func SignRequest(secret string, payload []byte, ts time.Time) (timestamp, signature string) {
	timestamp = strconv.FormatInt(ts.Unix(), 10)
	return timestamp, SignPayload(secret, signedMaterial(timestamp, payload))
}

// VerifyRequest checks signature, missing fields, and timestamp replay bounds.
func VerifyRequest(secret string, payload []byte, timestamp, signature string, now time.Time, maxSkew time.Duration) bool {
	if secret == "" || strings.TrimSpace(timestamp) == "" || strings.TrimSpace(signature) == "" {
		return false
	}
	unix, err := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64)
	if err != nil {
		return false
	}
	if maxSkew <= 0 {
		maxSkew = DefaultMaxSkew
	}
	delta := now.Sub(time.Unix(unix, 0))
	if delta < 0 {
		delta = -delta
	}
	if delta > maxSkew {
		return false
	}
	return VerifySignature(secret, signedMaterial(strings.TrimSpace(timestamp), payload), signature)
}

func signedMaterial(timestamp string, payload []byte) []byte {
	return append(append([]byte(timestamp), '.'), payload...)
}
