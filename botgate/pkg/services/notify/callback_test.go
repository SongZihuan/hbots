package notify_test

import (
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/services/notify"
)

func TestParseCallbackVerifiesSignatureAndRedactsPayload(t *testing.T) {
	now := time.Unix(1_700_000_200, 0).UTC()
	body := []byte(`{"to":"ops-lead","kind":"approval_reply","payload":{"work_id":"w-9","token":"tok_live_example"}}`)
	ts, sig := notify.SignRequest(testDeliverySecret, body, now)

	msg, err := notify.ParseCallback(testDeliverySecret, body, ts, sig, now, notify.DefaultMaxSkew)
	if err != nil {
		t.Fatalf("ParseCallback: %v", err)
	}
	if msg.To != "ops-lead" || msg.Kind != "approval_reply" {
		t.Fatalf("unexpected message: %#v", msg)
	}
	if msg.Payload["work_id"] != "w-9" || msg.Payload["token"] != notify.RedactedPlaceholder {
		t.Fatalf("callback payload not parsed/redacted: %#v", msg.Payload)
	}
}

func TestParseCallbackRejectsTamperReplayAndInvalidJSON(t *testing.T) {
	now := time.Unix(1_700_000_300, 0).UTC()
	body := []byte(`{"to":"bot-1","kind":"wakeup","payload":{"event":"run.wakeup"}}`)
	ts, sig := notify.SignRequest(testDeliverySecret, body, now)

	if _, err := notify.ParseCallback(testDeliverySecret, []byte(`{"to":"bot-1","kind":"wakeup"}`), ts, sig, now, notify.DefaultMaxSkew); err == nil {
		t.Fatal("tampered body accepted")
	}
	if _, err := notify.ParseCallback(testDeliverySecret, body, ts, sig, now.Add(notify.DefaultMaxSkew+time.Second), notify.DefaultMaxSkew); err == nil {
		t.Fatal("replayed callback accepted")
	}
	if _, err := notify.ParseCallback("", body, ts, sig, now, notify.DefaultMaxSkew); err == nil {
		t.Fatal("empty secret accepted")
	}

	badJSON := []byte(`{"to":`)
	badTS, badSig := notify.SignRequest(testDeliverySecret, badJSON, now)
	if _, err := notify.ParseCallback(testDeliverySecret, badJSON, badTS, badSig, now, notify.DefaultMaxSkew); err == nil {
		t.Fatal("invalid JSON accepted")
	}

	missingTo := []byte(`{"kind":"wakeup"}`)
	missTS, missSig := notify.SignRequest(testDeliverySecret, missingTo, now)
	if _, err := notify.ParseCallback(testDeliverySecret, missingTo, missTS, missSig, now, notify.DefaultMaxSkew); err == nil {
		t.Fatal("callback without to accepted")
	}
}
