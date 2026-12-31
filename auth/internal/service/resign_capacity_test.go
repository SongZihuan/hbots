package service

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestVerifyRejectsCapacityMismatchEvenWhenUserIsAdmin(t *testing.T) {
	svc, err := New(Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: []byte("gateway-signing-key")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}

	params, err := CanonicalInputParams(nil)
	if err != nil {
		t.Fatalf("CanonicalInputParams: %v", err)
	}
	req := RequestContext{Action: "ticket.approve", Params: params, RequestedAt: time.Now().UTC()}

	requester, err := svc.SignContext(*admin, req)
	if err != nil {
		t.Fatalf("SignContext: %v", err)
	}
	requesterTok, err := EncodeSignedContext(requester)
	if err != nil {
		t.Fatalf("EncodeSignedContext(requester): %v", err)
	}
	if _, err := svc.VerifyPipelineContext(requesterTok, "ticket.approve", nil); err != nil {
		t.Fatalf("default requester verify: %v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(requesterTok, "ticket.approve", nil, "", "approver"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("admin requester ticket must not satisfy approver capacity, err=%v", err)
	}

	approver, err := svc.issueSignedContext(*admin, req, IssuerGateway, "approver")
	if err != nil {
		t.Fatalf("issueSignedContext(approver): %v", err)
	}
	approverTok, err := EncodeSignedContext(approver)
	if err != nil {
		t.Fatalf("EncodeSignedContext(approver): %v", err)
	}
	if err := svc.Verify(approver, req, RoleAdmin); err != nil {
		t.Fatalf("approver ticket HMAC/role verify: %v", err)
	}
	if _, err := svc.VerifyPipelineContext(approverTok, "ticket.approve", nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("default verify must reject approver capacity, err=%v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(approverTok, "ticket.approve", nil, IssuerGateway, "approver"); err != nil {
		t.Fatalf("matching approver expect: %v", err)
	}

	otherIssuer, err := svc.issueSignedContext(*admin, req, "ticket", CapacityRequester)
	if err != nil {
		t.Fatalf("issueSignedContext(other issuer): %v", err)
	}
	otherTok, err := EncodeSignedContext(otherIssuer)
	if err != nil {
		t.Fatalf("EncodeSignedContext(other issuer): %v", err)
	}
	if _, err := svc.VerifyPipelineContext(otherTok, "ticket.approve", nil); err != nil {
		t.Fatalf("default verify ignores issuer: %v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(otherTok, "ticket.approve", nil, IssuerGateway, CapacityRequester); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("issuer mismatch err=%v, want ErrUnauthorized", err)
	}

	legacy := requester
	legacy.Issuer, legacy.Capacity = "", ""
	legacy.Signature = svc.signLegacy(legacy)
	legacyTok := encodeLegacyTicket(t, legacy)
	if _, err := svc.VerifyPipelineContext(legacyTok, "ticket.approve", nil); err != nil {
		t.Fatalf("legacy ticket default verify: %v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(legacyTok, "ticket.approve", nil, IssuerGateway, CapacityRequester); err != nil {
		t.Fatalf("legacy ticket as requester: %v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(legacyTok, "ticket.approve", nil, "", "approver"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("legacy ticket must not satisfy approver capacity, err=%v", err)
	}

	stripped := requester
	stripped.Issuer, stripped.Capacity = "", ""
	strippedTok := encodeLegacyTicket(t, stripped)
	if _, err := svc.VerifyPipelineContext(strippedTok, "ticket.approve", nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("new ticket with issuer/capacity stripped must fail legacy verify, err=%v", err)
	}
}

func encodeLegacyTicket(t *testing.T, signed SignedContext) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"user_id": signed.UserID, "name": signed.Name, "status": signed.Status, "roles": signed.Roles,
		"requested_at": signed.RequestedAt, "fingerprint": signed.Fingerprint, "issued_at": signed.IssuedAt,
		"signature": signed.Signature,
	})
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	return SignedContextPrefix + base64.RawURLEncoding.EncodeToString(raw)
}
