package workflow

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/SongZihuan/hbots/botgate/internal/core"
	"github.com/SongZihuan/hbots/botgate/internal/pipeline"
	"github.com/SongZihuan/hbots/contract"
)

type memRunStore struct {
	mu     sync.Mutex
	runs   map[string]*core.Run
	getErr error
}

func newMemRunStore() *memRunStore {
	return &memRunStore{runs: map[string]*core.Run{}}
}

func (s *memRunStore) CreateRun(_ context.Context, run *core.Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *run
	s.runs[run.ID] = &cp
	return nil
}

func (s *memRunStore) GetRun(_ context.Context, id string) (*core.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return nil, s.getErr
	}
	r, ok := s.runs[id]
	if !ok {
		return nil, core.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

func (s *memRunStore) UpdateRunStatus(_ context.Context, id string, status core.RunStatus, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runs[id]; ok {
		r.Status = status
		r.Error = errMsg
	}
	return nil
}

func (s *memRunStore) UpdateRunActorID(_ context.Context, id string, actorID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runs[id]; ok {
		r.ActorID = actorID
	}
	return nil
}

type captureParentGate struct {
	lastQueryParent string
	lastCmdParent   string
	queryCalls      int
	cmdCalls        int
}

func (g *captureParentGate) Query(ctx context.Context, _ core.ExecuteRequest) (*core.ExecuteResult, error) {
	g.queryCalls++
	g.lastQueryParent = core.ParentActorIDFromContext(ctx)
	return &core.ExecuteResult{Status: core.RunCompleted, Output: map[string]any{"parent": g.lastQueryParent}}, nil
}

func (g *captureParentGate) Command(ctx context.Context, _ core.ExecuteRequest) (*core.ExecuteResult, error) {
	g.cmdCalls++
	g.lastCmdParent = core.ParentActorIDFromContext(ctx)
	return &core.ExecuteResult{RunID: "child-1", Status: core.RunCompleted, Output: map[string]any{"parent": g.lastCmdParent}}, nil
}

type inspectActorStep struct {
	calls            int
	gotRunActor      string
	gotAdmittedActor string
	gotParentActor   string
	admitActor       string
}

func (s *inspectActorStep) Type() string { return "test.inspect" }
func (s *inspectActorStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (s *inspectActorStep) Execute(_ context.Context, _ contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	s.calls++
	if state.Run != nil {
		s.gotRunActor = state.Run.ActorID
	}
	s.gotAdmittedActor = state.AdmittedActorID
	s.gotParentActor = state.ParentActorID
	if s.admitActor != "" && state.SetAdmittedActor != nil {
		state.SetAdmittedActor(s.admitActor)
	}
	return map[string]any{"ok": true}, nil
}

func TestWorkflowBridgeRejectsReservedRunnerVars(t *testing.T) {
	b := &workflowBridge{runVars: map[string]string{}}
	for _, key := range []string{"actor_id", "runner.actor_id", "actor_name", "actor_roles"} {
		if err := b.SetRunnerVar(key, "u-evil"); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("SetRunnerVar(%q) err = %v, want reserved error", key, err)
		}
	}
	if err := b.SetRunnerVar("custom_key", "ok"); err != nil {
		t.Fatalf("SetRunnerVar(custom_key): %v", err)
	}
	if b.runVars["custom_key"] != "ok" {
		t.Fatalf("expected custom_key=ok, got %#v", b.runVars)
	}
}

func TestWorkflowActivitiesUsePersistedActorOnly(t *testing.T) {
	ctx := context.Background()
	st := newMemRunStore()
	if err := st.CreateRun(ctx, &core.Run{ID: "run-unadmitted", PipelineName: "p", ActorID: ""}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, &core.Run{ID: "run-admitted", PipelineName: "p", ActorID: "u-persisted"}); err != nil {
		t.Fatal(err)
	}

	step := &inspectActorStep{}
	gate := &captureParentGate{}
	rt := &Runner{
		store:    st,
		registry: pipeline.NewRegistry(step),
		gate:     gate,
	}

	// Poisoned RunVars["actor_id"] must be ignored when persisted runs.actor_id is empty.
	res, err := rt.actExecuteStep(ctx, execStepIn{
		RunID:        "run-unadmitted",
		PipelineName: "p",
		Kind:         core.KindCommand,
		Mode:         core.ModeAsync,
		RunVars:      map[string]string{"actor_id": "u-spoofed"},
		Step:         core.StepSpec{ID: "s1", Type: "test.inspect"},
	})
	if err != nil {
		t.Fatalf("actExecuteStep unadmitted: %v", err)
	}
	if step.gotRunActor != "" || step.gotAdmittedActor != "" || res.AdmittedActorID != "" {
		t.Fatalf("expected empty actor for unadmitted run, got run=%q admitted=%q out=%q", step.gotRunActor, step.gotAdmittedActor, res.AdmittedActorID)
	}
	if _, err := rt.actQueryPipeline(ctx, subPipelineIn{RunID: "run-unadmitted", PipelineName: "child"}); err != nil {
		t.Fatalf("actQueryPipeline unadmitted: %v", err)
	}
	if _, err := rt.actCommandPipeline(ctx, subPipelineIn{RunID: "run-unadmitted", PipelineName: "child"}); err != nil {
		t.Fatalf("actCommandPipeline unadmitted: %v", err)
	}
	if gate.lastQueryParent != "" || gate.lastCmdParent != "" {
		t.Fatalf("expected empty parent actor for unadmitted run, got query=%q cmd=%q", gate.lastQueryParent, gate.lastCmdParent)
	}

	// Persisted runs.actor_id overrides poisoned RunVars["actor_id"] and propagates to child calls.
	res, err = rt.actExecuteStep(ctx, execStepIn{
		RunID:        "run-admitted",
		PipelineName: "p",
		Kind:         core.KindCommand,
		Mode:         core.ModeAsync,
		RunVars:      map[string]string{"actor_id": "u-spoofed"},
		Step:         core.StepSpec{ID: "s2", Type: "test.inspect"},
	})
	if err != nil {
		t.Fatalf("actExecuteStep admitted: %v", err)
	}
	if step.gotRunActor != "u-persisted" || step.gotAdmittedActor != "u-persisted" || res.AdmittedActorID != "u-persisted" {
		t.Fatalf("expected u-persisted, got run=%q admitted=%q out=%q", step.gotRunActor, step.gotAdmittedActor, res.AdmittedActorID)
	}
	if _, err := rt.actQueryPipeline(ctx, subPipelineIn{RunID: "run-admitted", PipelineName: "child"}); err != nil {
		t.Fatalf("actQueryPipeline admitted: %v", err)
	}
	if _, err := rt.actCommandPipeline(ctx, subPipelineIn{RunID: "run-admitted", PipelineName: "child"}); err != nil {
		t.Fatalf("actCommandPipeline admitted: %v", err)
	}
	if gate.lastQueryParent != "u-persisted" || gate.lastCmdParent != "u-persisted" {
		t.Fatalf("expected u-persisted parent actor, got query=%q cmd=%q", gate.lastQueryParent, gate.lastCmdParent)
	}

	// SetAdmittedActor inside actExecuteStep persists into runs.actor_id.
	step.admitActor = "u-new"
	if err := st.CreateRun(ctx, &core.Run{ID: "run-late-admit", PipelineName: "p", ActorID: ""}); err != nil {
		t.Fatal(err)
	}
	res, err = rt.actExecuteStep(ctx, execStepIn{
		RunID:        "run-late-admit",
		PipelineName: "p",
		Kind:         core.KindCommand,
		Mode:         core.ModeAsync,
		Step:         core.StepSpec{ID: "s3", Type: "test.inspect"},
	})
	if err != nil {
		t.Fatalf("actExecuteStep late admit: %v", err)
	}
	saved, err := st.GetRun(ctx, "run-late-admit")
	if err != nil || saved.ActorID != "u-new" || res.AdmittedActorID != "u-new" {
		t.Fatalf("expected persisted ActorID=u-new, got saved=%#v out=%q err=%v", saved, res.AdmittedActorID, err)
	}
}

func TestWorkflowActivitiesPropagateStoreReadErrors(t *testing.T) {
	ctx := context.Background()
	storeErr := errors.New("sqlite busy")
	st := newMemRunStore()
	if err := st.CreateRun(ctx, &core.Run{ID: "run-admitted", PipelineName: "p", ActorID: "u-persisted"}); err != nil {
		t.Fatal(err)
	}
	st.getErr = storeErr

	step := &inspectActorStep{}
	gate := &captureParentGate{}
	rt := &Runner{
		store:    st,
		registry: pipeline.NewRegistry(step),
		gate:     gate,
	}

	if _, err := rt.actExecuteStep(ctx, execStepIn{
		RunID:        "run-admitted",
		PipelineName: "p",
		Kind:         core.KindCommand,
		Mode:         core.ModeAsync,
		Step:         core.StepSpec{ID: "s1", Type: "test.inspect"},
	}); !errors.Is(err, storeErr) {
		t.Fatalf("actExecuteStep err = %v, want %v", err, storeErr)
	}
	if step.calls != 0 {
		t.Fatalf("expected step not to execute on store read error, got %d calls", step.calls)
	}

	if _, err := rt.actQueryPipeline(ctx, subPipelineIn{
		RunID:         "run-admitted",
		PipelineName:  "child",
		ParentActorID: "u-old-parent",
	}); !errors.Is(err, storeErr) {
		t.Fatalf("actQueryPipeline err = %v, want %v", err, storeErr)
	}
	if gate.queryCalls != 0 {
		t.Fatalf("expected gate.Query not to be called on store read error, got %d calls", gate.queryCalls)
	}

	if _, err := rt.actCommandPipeline(ctx, subPipelineIn{
		RunID:         "run-admitted",
		PipelineName:  "child",
		ParentActorID: "u-old-parent",
	}); !errors.Is(err, storeErr) {
		t.Fatalf("actCommandPipeline err = %v, want %v", err, storeErr)
	}
	if gate.cmdCalls != 0 {
		t.Fatalf("expected gate.Command not to be called on store read error, got %d calls", gate.cmdCalls)
	}

	// Nil store and empty runID return empty actor with no error.
	nilStoreRunner := &Runner{}
	if actor, err := nilStoreRunner.persistedRunActorID(ctx, "run-admitted"); err != nil || actor != "" {
		t.Fatalf("nil store persistedRunActorID = (%q, %v), want (\"\", nil)", actor, err)
	}
	st.getErr = nil
	if actor, err := rt.persistedRunActorID(ctx, "  "); err != nil || actor != "" {
		t.Fatalf("empty runID persistedRunActorID = (%q, %v), want (\"\", nil)", actor, err)
	}

	// Not-found errors (core.ErrNotFound and sql.ErrNoRows) are treated as no persisted actor.
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "core.ErrNotFound", err: core.ErrNotFound},
		{name: "sql.ErrNoRows", err: sql.ErrNoRows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st.getErr = tc.err
			step.calls = 0

			actor, err := rt.persistedRunActorID(ctx, "run-missing")
			if err != nil || actor != "" {
				t.Fatalf("persistedRunActorID = (%q, %v), want (\"\", nil)", actor, err)
			}

			parent, err := rt.subPipelineParentActorID(ctx, subPipelineIn{
				RunID:         "run-missing",
				PipelineName:  "child",
				ParentActorID: "u-old-parent",
			})
			if err != nil || parent != "u-old-parent" {
				t.Fatalf("subPipelineParentActorID = (%q, %v), want (\"u-old-parent\", nil)", parent, err)
			}

			if _, err := rt.actExecuteStep(ctx, execStepIn{
				RunID:        "run-missing",
				PipelineName: "p",
				Kind:         core.KindCommand,
				Mode:         core.ModeAsync,
				Step:         core.StepSpec{ID: "s-missing", Type: "test.inspect"},
			}); err != nil {
				t.Fatalf("actExecuteStep err = %v, want nil", err)
			}
			if step.calls != 1 {
				t.Fatalf("expected step to execute once on not-found, got %d calls", step.calls)
			}
		})
	}
}
