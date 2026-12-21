package githubflow_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/services/githubflow"
)

const testSecret = "whsec_githubflow_unit_test"

func TestParseRepoAndDedupKey(t *testing.T) {
	repo, err := githubflow.ParseRepo(" acme/app ")
	if err != nil {
		t.Fatalf("ParseRepo: %v", err)
	}
	if repo.FullName() != "acme/app" {
		t.Fatalf("unexpected repo: %+v", repo)
	}
	if _, err := githubflow.ParseRepo("acme"); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected invalid repo error, got %v", err)
	}
	if _, err := githubflow.ParseRepo("acme/app/extra"); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected nested repo error, got %v", err)
	}

	lock := githubflow.ApprovalLock{
		Action: githubflow.ActionMerge, Owner: "acme", Name: "app",
		PRNumber: 12, HeadSHA: "ABC123", Environment: "prod",
	}
	if got := lock.DedupKey(); got != "merge:acme/app:12:abc123:prod:" {
		t.Fatalf("unexpected dedup key: %q", got)
	}
	cased := githubflow.ApprovalLock{
		Action: githubflow.ActionMerge, Owner: " Acme ", Name: " App ",
		PRNumber: 12, HeadSHA: "ABC123", Environment: "prod",
	}
	if cased.DedupKey() != lock.DedupKey() {
		t.Fatalf("repo case/space should normalize: %q vs %q", cased.DedupKey(), lock.DedupKey())
	}
	relA := githubflow.ApprovalLock{Action: githubflow.ActionRelease, Owner: "acme", Name: "app", HeadSHA: "abc123", Environment: "prod", ReleaseTag: "v1.0.0"}
	relB := githubflow.ApprovalLock{Action: githubflow.ActionRelease, Owner: "acme", Name: "app", HeadSHA: "abc123", Environment: "prod", ReleaseTag: "v1.0.1"}
	if relA.DedupKey() == relB.DedupKey() {
		t.Fatalf("distinct release tags must not share dedup key: %q", relA.DedupKey())
	}
	if err := githubflow.MatchSHA("abc123", "ABC123"); err != nil {
		t.Fatalf("MatchSHA equal fold: %v", err)
	}
	if err := githubflow.MatchSHA("deadbeef", "abc123"); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected SHA mismatch, got %v", err)
	}
	if err := githubflow.MatchSHA("abc123", ""); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected missing SHA error, got %v", err)
	}
}

func TestVerifySignatureAcceptsValidAndRejectsTamper(t *testing.T) {
	payload := []byte(`{"action":"opened"}`)
	sig := githubflow.SignPayload(testSecret, payload)
	if err := githubflow.VerifySignature(testSecret, payload, sig); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := githubflow.VerifySignature(testSecret, []byte(`{"action":"closed"}`), sig); !errors.Is(err, gate.ErrUnauthorized) {
		t.Fatalf("expected tampered payload rejection, got %v", err)
	}
	if err := githubflow.VerifySignature("other_secret", payload, sig); !errors.Is(err, gate.ErrUnauthorized) {
		t.Fatalf("expected wrong secret rejection, got %v", err)
	}
}

func TestVerifySignatureRejectsMalformedHeaders(t *testing.T) {
	payload := []byte(`{"zen":"ok"}`)
	cases := []string{
		"",
		"sha1=abcdef",
		"sha256=",
		"sha256=not-hex",
		"sha256=zz",
		githubflow.SignPayload(testSecret, payload)[:10],
	}
	for _, sig := range cases {
		if err := githubflow.VerifySignature(testSecret, payload, sig); !errors.Is(err, gate.ErrUnauthorized) {
			t.Fatalf("signature %q: expected unauthorized, got %v", sig, err)
		}
	}
	if err := githubflow.VerifySignature("", payload, githubflow.SignPayload(testSecret, payload)); !errors.Is(err, gate.ErrUnauthorized) {
		t.Fatalf("expected empty secret rejection, got %v", err)
	}
}

func TestParsePullRequestAndReleaseEvents(t *testing.T) {
	prPayload := []byte(`{
		"action":"synchronize",
		"number":12,
		"pull_request":{"number":12,"head":{"sha":"aaa111"}},
		"repository":{"name":"app","full_name":"acme/app","owner":{"login":"acme"}}
	}`)
	ev, err := githubflow.ParseEvent(githubflow.EventPullRequest, "deliv-1", prPayload)
	if err != nil {
		t.Fatalf("ParseEvent PR: %v", err)
	}
	if ev.Type != githubflow.EventPullRequest || ev.Action != "synchronize" || ev.PRNumber != 12 || ev.HeadSHA != "aaa111" {
		t.Fatalf("unexpected PR event: %+v", ev)
	}
	if ev.Repo.FullName() != "acme/app" || ev.DeliveryID != "deliv-1" {
		t.Fatalf("unexpected PR identity: %+v", ev)
	}

	const releaseSHA = "0123456789abcdef0123456789abcdef01234567"
	relPayload := []byte(`{
		"action":"published",
		"release":{"tag_name":"v1.0.0","target_commitish":"` + releaseSHA + `"},
		"repository":{"full_name":"acme/app"}
	}`)
	rel, err := githubflow.ParseEvent(githubflow.EventRelease, "deliv-2", relPayload)
	if err != nil {
		t.Fatalf("ParseEvent release: %v", err)
	}
	if rel.ReleaseTag != "v1.0.0" || rel.HeadSHA != releaseSHA || rel.Repo.FullName() != "acme/app" {
		t.Fatalf("unexpected release event: %+v", rel)
	}

	branchPayload := []byte(`{
		"action":"published",
		"release":{"tag_name":"v1.0.0","target_commitish":"main"},
		"repository":{"full_name":"acme/app"}
	}`)
	branchRel, err := githubflow.ParseEvent(githubflow.EventRelease, "deliv-2b", branchPayload)
	if err != nil {
		t.Fatalf("ParseEvent release branch: %v", err)
	}
	if branchRel.HeadSHA != "" || branchRel.ReleaseTag != "v1.0.0" {
		t.Fatalf("branch target_commitish must not become HeadSHA: %+v", branchRel)
	}

	const releaseSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sha256Payload := []byte(`{
		"action":"published",
		"release":{"tag_name":"v2.0.0","target_commitish":"` + releaseSHA256 + `"},
		"repository":{"full_name":"acme/app"}
	}`)
	sha256Rel, err := githubflow.ParseEvent(githubflow.EventRelease, "deliv-2c", sha256Payload)
	if err != nil {
		t.Fatalf("ParseEvent release sha256: %v", err)
	}
	if sha256Rel.HeadSHA != releaseSHA256 || sha256Rel.ReleaseTag != "v2.0.0" {
		t.Fatalf("SHA-256 target_commitish should become HeadSHA: %+v", sha256Rel)
	}

	ping, err := githubflow.ParseEvent(githubflow.EventPing, "deliv-3", []byte(`{"zen":"Keep it logically awesome."}`))
	if err != nil {
		t.Fatalf("ParseEvent ping: %v", err)
	}
	if ping.Type != githubflow.EventPing || ping.Repo.FullName() != "" {
		t.Fatalf("unexpected ping event: %+v", ping)
	}
}

func TestParseEventRejectsInvalidInput(t *testing.T) {
	if _, err := githubflow.ParseEvent("", "deliv", []byte(`{}`)); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected missing event type, got %v", err)
	}
	if _, err := githubflow.ParseEvent(githubflow.EventPing, "", []byte(`{}`)); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected missing delivery id, got %v", err)
	}
	if _, err := githubflow.ParseEvent(githubflow.EventPullRequest, "deliv", []byte(`{`)); err == nil {
		t.Fatal("expected invalid JSON error")
	}
}

func TestAcceptWebhookVerifiesThenParses(t *testing.T) {
	payload := []byte(`{"action":"opened","number":7,"repository":{"name":"app","owner":{"login":"acme"}}}`)
	sig := githubflow.SignPayload(testSecret, payload)
	ev, err := githubflow.AcceptWebhook(testSecret, sig, githubflow.EventPullRequest, "deliv-ok", payload)
	if err != nil {
		t.Fatalf("AcceptWebhook: %v", err)
	}
	if ev.PRNumber != 7 || ev.Repo.Owner != "acme" {
		t.Fatalf("unexpected accepted event: %+v", ev)
	}
	if _, err := githubflow.AcceptWebhook(testSecret, "sha256=00", githubflow.EventPullRequest, "deliv-bad", payload); !errors.Is(err, gate.ErrUnauthorized) {
		t.Fatalf("expected unauthorized accept, got %v", err)
	}
}

func openTestStore(t *testing.T, path string) *githubflow.Store {
	t.Helper()
	st, err := githubflow.OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestStoreDeliveryIdempotencyAndMemory(t *testing.T) {
	st := openTestStore(t, ":memory:")
	ctx := context.Background()

	inserted, err := st.RecordDelivery(ctx, "deliv-1", githubflow.EventPullRequest)
	if err != nil || !inserted {
		t.Fatalf("first delivery: inserted=%v err=%v", inserted, err)
	}
	inserted, err = st.RecordDelivery(ctx, "deliv-1", githubflow.EventPullRequest)
	if err != nil || inserted {
		t.Fatalf("duplicate delivery should be ignored: inserted=%v err=%v", inserted, err)
	}
	if _, err := st.RecordDelivery(ctx, "  ", githubflow.EventPing); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected empty delivery rejection, got %v", err)
	}
}

func TestStoreFlowReadWriteAndDedup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "githubflow.db")
	st := openTestStore(t, path)
	ctx := context.Background()

	rec := &githubflow.FlowRecord{
		ID:         "flow-1",
		DeliveryID: "deliv-9",
		Lock: githubflow.ApprovalLock{
			Action: githubflow.ActionMerge, Owner: "acme", Name: "app",
			PRNumber: 12, HeadSHA: "aaa111", Environment: "prod",
		},
	}
	saved, err := st.PutFlow(ctx, rec)
	if err != nil {
		t.Fatalf("PutFlow: %v", err)
	}
	if saved.ID != "flow-1" || saved.Status != githubflow.StatusPending || saved.DedupKey == "" {
		t.Fatalf("unexpected saved flow: %+v", saved)
	}

	dup, err := st.PutFlow(ctx, &githubflow.FlowRecord{
		ID: "flow-2",
		Lock: githubflow.ApprovalLock{
			Action: githubflow.ActionMerge, Owner: "acme", Name: "app",
			PRNumber: 12, HeadSHA: "aaa111", Environment: "prod",
		},
		Status: githubflow.StatusApproved,
	})
	if err != nil {
		t.Fatalf("duplicate PutFlow: %v", err)
	}
	if dup.ID != "flow-1" || dup.Status != githubflow.StatusPending {
		t.Fatalf("dedup should keep original flow, got %+v", dup)
	}

	if err := st.UpdateFlowStatus(ctx, "flow-1", githubflow.StatusApproved, "human ok"); err != nil {
		t.Fatalf("UpdateFlowStatus: %v", err)
	}
	got, err := st.GetFlow(ctx, "flow-1")
	if err != nil {
		t.Fatalf("GetFlow: %v", err)
	}
	if got.Status != githubflow.StatusApproved || got.Reason != "human ok" {
		t.Fatalf("unexpected updated flow: %+v", got)
	}
	byKey, err := st.GetFlowByDedupKey(ctx, saved.DedupKey)
	if err != nil || byKey.ID != "flow-1" {
		t.Fatalf("GetFlowByDedupKey: %+v err=%v", byKey, err)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := st.GetFlow(ctx, "flow-1"); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected closed store error, got %v", err)
	}

	reopened := openTestStore(t, path)
	persisted, err := reopened.GetFlow(ctx, "flow-1")
	if err != nil {
		t.Fatalf("reopen GetFlow: %v", err)
	}
	if persisted.Status != githubflow.StatusApproved || persisted.Lock.HeadSHA != "aaa111" {
		t.Fatalf("unexpected persisted flow: %+v", persisted)
	}
}

func TestStoreMissingAndInvalidBoundaries(t *testing.T) {
	st := openTestStore(t, ":memory:")
	ctx := context.Background()

	if _, err := st.GetFlow(ctx, "missing"); !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
	if err := st.UpdateFlowStatus(ctx, "missing", githubflow.StatusFailed, "gone"); !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("expected update not found, got %v", err)
	}
	if err := st.UpdateFlowStatus(ctx, "missing", githubflow.ApprovalStatus("nope"), ""); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected invalid status, got %v", err)
	}
	if _, err := st.PutFlow(ctx, &githubflow.FlowRecord{}); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected missing id, got %v", err)
	}
	if _, err := st.PutFlow(ctx, &githubflow.FlowRecord{ID: "x", Status: githubflow.ApprovalStatus("bad")}); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected invalid put status, got %v", err)
	}
	if _, err := githubflow.OpenStore(""); err == nil {
		t.Fatal("expected empty path rejection")
	}
}

func TestStoreReleaseTagDedupAndConcurrentStatus(t *testing.T) {
	st := openTestStore(t, ":memory:")
	ctx := context.Background()

	first, err := st.PutFlow(ctx, &githubflow.FlowRecord{
		ID: "rel-1",
		Lock: githubflow.ApprovalLock{
			Action: githubflow.ActionRelease, Owner: "Acme", Name: "App",
			HeadSHA: "aaa111", Environment: "prod", ReleaseTag: "v1.0.0",
		},
	})
	if err != nil {
		t.Fatalf("PutFlow v1.0.0: %v", err)
	}
	second, err := st.PutFlow(ctx, &githubflow.FlowRecord{
		ID: "rel-2",
		Lock: githubflow.ApprovalLock{
			Action: githubflow.ActionRelease, Owner: "acme", Name: "app",
			HeadSHA: "aaa111", Environment: "prod", ReleaseTag: "v1.0.1",
		},
	})
	if err != nil {
		t.Fatalf("PutFlow v1.0.1: %v", err)
	}
	if first.ID != "rel-1" || second.ID != "rel-2" {
		t.Fatalf("release tags should persist as distinct flows: %+v %+v", first, second)
	}
	sameRepo, err := st.PutFlow(ctx, &githubflow.FlowRecord{
		ID: "rel-3",
		Lock: githubflow.ApprovalLock{
			Action: githubflow.ActionRelease, Owner: " ACME ", Name: " APP ",
			HeadSHA: "aaa111", Environment: "prod", ReleaseTag: "v1.0.0",
		},
	})
	if err != nil {
		t.Fatalf("PutFlow normalized repo: %v", err)
	}
	if sameRepo.ID != "rel-1" {
		t.Fatalf("normalized repo should hit existing release flow, got %+v", sameRepo)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errCh <- st.UpdateFlowStatus(ctx, "rel-1", githubflow.StatusApproved, "concurrent")
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent UpdateFlowStatus: %v", err)
		}
	}
	got, err := st.GetFlow(ctx, "rel-1")
	if err != nil {
		t.Fatalf("GetFlow after concurrent updates: %v", err)
	}
	if got.Status != githubflow.StatusApproved || got.Reason != "concurrent" || !got.Status.Valid() {
		t.Fatalf("concurrent updates left inconsistent flow: %+v", got)
	}
}

func TestSaveFlowIfAndTicketSentDoNotClobberAdvancedStatus(t *testing.T) {
	st := openTestStore(t, ":memory:")
	ctx := context.Background()
	rec := &githubflow.FlowRecord{
		ID: "flow-cas", Status: githubflow.StatusPending, AutoSettle: true, Mode: githubflow.ModeRelease,
		Lock: githubflow.ApprovalLock{Action: githubflow.ActionMerge, Owner: "acme", Name: "app", PRNumber: 12, HeadSHA: "aaa111"},
	}
	if _, err := st.PutFlow(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.UpdateFlowIf(ctx, "flow-cas", githubflow.StatusPending, githubflow.StatusApproved, "lgtm"); err != nil || !ok {
		t.Fatalf("approve cas: ok=%v err=%v", ok, err)
	}
	stale := *rec
	stale.Status = githubflow.StatusPending
	stale.TicketSent = true
	if ok, err := st.SaveFlowIf(ctx, &stale, githubflow.StatusPending); err != nil || ok {
		t.Fatalf("stale save must not clobber approved: ok=%v err=%v", ok, err)
	}
	if ok, err := st.MarkTicketSentIf(ctx, "flow-cas", githubflow.StatusPending); err != nil || ok {
		t.Fatalf("ticket mark must require pending: ok=%v err=%v", ok, err)
	}
	got, err := st.GetFlow(ctx, "flow-cas")
	if err != nil || got.Status != githubflow.StatusApproved || got.TicketSent {
		t.Fatalf("advanced status overwritten: %+v err=%v", got, err)
	}
}
