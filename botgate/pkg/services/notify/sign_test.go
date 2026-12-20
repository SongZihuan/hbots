package notify_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/services/notify"
)

const testHMACKey = "test-notify-hmac-key"

func TestSignAndVerifyPayloadRoundTrip(t *testing.T) {
	payload := []byte(`{"kind":"approval","to":"alice"}`)
	sig := notify.SignPayload(testHMACKey, payload)
	if sig == "" || sig[:7] != "sha256=" {
		t.Fatalf("unexpected signature format: %q", sig)
	}
	if !notify.VerifySignature(testHMACKey, payload, sig) {
		t.Fatal("valid signature rejected")
	}
}

func TestVerifySignatureRejectsTamperMissingAndWrongSecret(t *testing.T) {
	payload := []byte(`{"kind":"callback"}`)
	sig := notify.SignPayload(testHMACKey, payload)

	if notify.VerifySignature(testHMACKey, []byte(`{"kind":"callback","x":1}`), sig) {
		t.Fatal("tampered payload accepted")
	}
	if notify.VerifySignature(testHMACKey, payload, "") {
		t.Fatal("missing signature accepted")
	}
	if notify.VerifySignature(testHMACKey, payload, "sha256=00") {
		t.Fatal("truncated signature accepted")
	}
	if notify.VerifySignature("other-test-key", payload, sig) {
		t.Fatal("wrong secret accepted")
	}
	if notify.VerifySignature("", payload, sig) {
		t.Fatal("empty secret accepted")
	}
	if notify.VerifySignature(testHMACKey, payload, "md5=abcd") {
		t.Fatal("unexpected algorithm prefix accepted")
	}
}

func TestVerifyRequestAcceptsFreshTimestampAndRejectsReplayWindow(t *testing.T) {
	payload := []byte(`{"kind":"bot.callback","to":"bot-1"}`)
	now := time.Unix(1_700_000_000, 0).UTC()
	ts, sig := notify.SignRequest(testHMACKey, payload, now)

	if ts != strconv.FormatInt(now.Unix(), 10) {
		t.Fatalf("timestamp = %q, want unix seconds", ts)
	}
	if !notify.VerifyRequest(testHMACKey, payload, ts, sig, now, notify.DefaultMaxSkew) {
		t.Fatal("fresh signed request rejected")
	}
	if !notify.VerifyRequest(testHMACKey, payload, ts, sig, now.Add(notify.DefaultMaxSkew), notify.DefaultMaxSkew) {
		t.Fatal("timestamp at skew boundary rejected")
	}
	if notify.VerifyRequest(testHMACKey, payload, ts, sig, now.Add(notify.DefaultMaxSkew+time.Second), notify.DefaultMaxSkew) {
		t.Fatal("expired timestamp accepted (replay)")
	}
	if notify.VerifyRequest(testHMACKey, payload, ts, sig, now.Add(-notify.DefaultMaxSkew-time.Second), notify.DefaultMaxSkew) {
		t.Fatal("future timestamp beyond skew accepted")
	}
}

func TestVerifyRequestRejectsMissingTimestampTamperAndEmptySecret(t *testing.T) {
	payload := []byte(`{"ok":true}`)
	now := time.Unix(1_700_000_100, 0).UTC()
	ts, sig := notify.SignRequest(testHMACKey, payload, now)

	if notify.VerifyRequest(testHMACKey, payload, "", sig, now, notify.DefaultMaxSkew) {
		t.Fatal("missing timestamp accepted")
	}
	if notify.VerifyRequest(testHMACKey, payload, ts, "", now, notify.DefaultMaxSkew) {
		t.Fatal("missing signature accepted")
	}
	if notify.VerifyRequest(testHMACKey, []byte(`{"ok":false}`), ts, sig, now, notify.DefaultMaxSkew) {
		t.Fatal("tampered payload accepted")
	}
	if notify.VerifyRequest(testHMACKey, payload, "not-a-unix-ts", sig, now, notify.DefaultMaxSkew) {
		t.Fatal("malformed timestamp accepted")
	}
	if notify.VerifyRequest("", payload, ts, sig, now, notify.DefaultMaxSkew) {
		t.Fatal("empty secret accepted")
	}

	otherTS := strconv.FormatInt(now.Add(time.Minute).Unix(), 10)
	if notify.VerifyRequest(testHMACKey, payload, otherTS, sig, now, notify.DefaultMaxSkew) {
		t.Fatal("signature reused with a different timestamp")
	}
}
