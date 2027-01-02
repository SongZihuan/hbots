package runtime_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/botgate/runtime"
	"github.com/SongZihuan/hbots/contract"
)

type stubStep struct {
	stepType string
	caps     contract.StepCapabilities
	execFn   func(ctx context.Context, step contract.StepSpec, state *contract.StepState) (map[string]any, error)
}

func (s *stubStep) Type() string                            { return s.stepType }
func (s *stubStep) Capabilities() contract.StepCapabilities { return s.caps }
func (s *stubStep) Execute(ctx context.Context, step contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	if s.execFn != nil {
		return s.execFn(ctx, step, state)
	}
	return map[string]any{"ok": true}, nil
}

type stubGate struct {
	lastQuery  commonpipeline.ExecuteRequest
	lastCmd    commonpipeline.ExecuteRequest
	queryCalls int
	cmdCalls   int
}

func (g *stubGate) Query(_ context.Context, req commonpipeline.ExecuteRequest) (*commonpipeline.ExecuteResult, error) {
	g.queryCalls++
	g.lastQuery = req
	return &commonpipeline.ExecuteResult{Status: commonpipeline.RunCompleted, Output: map[string]any{"q": true}}, nil
}

func (g *stubGate) Command(_ context.Context, req commonpipeline.ExecuteRequest) (*commonpipeline.ExecuteResult, error) {
	g.cmdCalls++
	g.lastCmd = req
	return &commonpipeline.ExecuteResult{RunID: "sub-1", Status: commonpipeline.RunCompleted, Output: map[string]any{"c": true}}, nil
}

func TestRegistryFiltering(t *testing.T) {
	reg := runtime.NewRegistry(
		&stubStep{stepType: "demo.read", caps: contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}},
		&stubStep{stepType: "demo.write", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}},
		&stubStep{stepType: "demo.sync_only", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepSync}},
		&stubStep{stepType: "demo.async_only", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepAsync}},
	)

	if _, err := reg.GetAllowed("demo.write", commonpipeline.KindQuery, commonpipeline.ModeSync); err == nil {
		t.Fatal("expected write step rejected in query/sync")
	}
	if _, err := reg.GetAllowed("demo.async_only", commonpipeline.KindCommand, commonpipeline.ModeSync); err == nil {
		t.Fatal("expected async_only step rejected in command/sync")
	}
	got := reg.AllowedTypes(commonpipeline.KindCommand, commonpipeline.ModeAsync)
	if len(got) != 3 || got[0] != "demo.async_only" || got[1] != "demo.read" || got[2] != "demo.write" {
		t.Fatalf("AllowedTypes(command, async) = %v", got)
	}
}

func TestForStageGuardRestrictionsAndSysStage(t *testing.T) {
	var seenStage string
	reg := runtime.NewRegistry(&stubStep{
		stepType: "demo.read",
		caps:     contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth},
		execFn: func(ctx context.Context, _ contract.StepSpec, state *contract.StepState) (map[string]any, error) {
			seenStage, _ = state.Vars.Get(ctx, "sys", "stage")
			return map[string]any{"stage": seenStage}, nil
		},
	})
	factory := runtime.NewFactory(runtime.Deps{Registry: reg, Gate: &stubGate{}})
	pipe := &commonpipeline.Pipeline{Name: "p", Kind: commonpipeline.KindCommand, Mode: commonpipeline.ModeAsync}
	sess := factory.NewSession(context.Background(), commonruntime.SessionOptions{
		RunID:    "run-1",
		Pipeline: pipe,
		Mode:     commonpipeline.ModeAsync,
	})

	guardRT := factory.ForStage(sess, "guard_auth", true)
	if guardRT.PipelineKind() != commonpipeline.KindQuery || guardRT.ExecutionMode() != commonpipeline.ModeSync {
		t.Fatalf("guard must tighten to query/sync, got %s/%s", guardRT.PipelineKind(), guardRT.ExecutionMode())
	}
	if stage, err := guardRT.GetVar("sys", "stage"); err != nil || stage != "guard_auth" {
		t.Fatalf("sys.stage = %q, %v", stage, err)
	}
	if err := guardRT.SetRunnerVar("k", "v"); err == nil {
		t.Fatal("guard must reject SetRunnerVar")
	}
	if _, err := guardRT.Command("sub", nil, nil); err == nil {
		t.Fatal("guard must reject Command")
	}
	if err := guardRT.Sleep(time.Millisecond); err == nil {
		t.Fatal("guard must reject Sleep")
	}
	if _, _, err := guardRT.WaitEvent("ev", "", time.Millisecond); err == nil {
		t.Fatal("guard must reject WaitEvent")
	}
	if _, err := guardRT.CallBinding("demo.read", nil, commonpipeline.KindCommand, commonpipeline.ModeAsync); err != nil {
		t.Fatalf("guard CallBinding read failed: %v", err)
	}
	if seenStage != "guard_auth" {
		t.Fatalf("step saw sys.stage = %q, want guard_auth", seenStage)
	}
}

func TestSessionDeltaBudgetAndInjectedWaitHooks(t *testing.T) {
	var runMetaWasNil bool
	reg := runtime.NewRegistry(&stubStep{
		stepType: "demo.issue",
		caps:     contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth},
		execFn: func(_ context.Context, _ contract.StepSpec, state *contract.StepState) (map[string]any, error) {
			runMetaWasNil = state.Run == nil
			state.SetRunVar("actor_id", "bot-1")
			state.SetRunSecret("tok", "secret-val")
			return map[string]any{"issued": true}, nil
		},
	})
	gate := &stubGate{}
	factory := runtime.NewFactory(runtime.Deps{Registry: reg, Gate: gate})
	pipe := &commonpipeline.Pipeline{Name: "p", Kind: commonpipeline.KindCommand, Mode: commonpipeline.ModeSync}

	budget := callctx.New(commonpipeline.CallLimits{MaxDepth: 2, MaxCalls: 2})
	ctx := callctx.WithBudget(context.Background(), budget)
	var slept time.Duration
	sess := factory.NewSession(ctx, commonruntime.SessionOptions{
		RunID:          "run-42",
		Pipeline:       pipe,
		Mode:           commonpipeline.ModeSync,
		InitialSecrets: map[string]string{"init": "v"},
		Hooks: commonruntime.Hooks{
			Sleep: func(d time.Duration) error {
				slept = d
				return nil
			},
			WaitEvent: func(event, matchKey string, _ time.Duration) (map[string]any, bool, error) {
				return map[string]any{"event": event, "match": matchKey}, false, nil
			},
		},
	})

	if _, err := sess.CallBinding("demo.issue", nil, commonpipeline.KindCommand, commonpipeline.ModeSync); err != nil {
		t.Fatalf("CallBinding: %v", err)
	}
	if runMetaWasNil {
		t.Fatal("expected state.Run to be set when RunID is non-empty")
	}
	if got := sess.RunVarsSnapshot()["actor_id"]; got != "bot-1" {
		t.Fatalf("RunVarsSnapshot actor_id = %q", got)
	}
	if got := sess.FilterRunnerSecrets([]string{"tok", "missing"}); got["tok"] != "secret-val" || len(got) != 1 {
		t.Fatalf("FilterRunnerSecrets = %#v", got)
	}
	if _, err := sess.Query("child-q", map[string]any{"a": 1}, nil); err != nil {
		t.Fatalf("Query: %v", err)
	}
	// 第三次派生应触发共享原子计数器 max_calls=2
	if _, err := sess.Command("child-c", nil, nil); !errors.Is(err, commonpipeline.ErrCallLimitExceeded) {
		t.Fatalf("expected ErrCallLimitExceeded, got %v", err)
	}
	if err := sess.Sleep(25 * time.Millisecond); err != nil || slept != 25*time.Millisecond {
		t.Fatalf("Sleep hook: err=%v slept=%v", err, slept)
	}
	payload, timedOut, err := sess.WaitEvent("ev", "k", time.Second)
	if err != nil || timedOut || payload["match"] != "k" {
		t.Fatalf("WaitEvent hook: payload=%#v timedOut=%v err=%v", payload, timedOut, err)
	}
}

func TestSessionWithoutWaitHooksRejectsWaitPrimitives(t *testing.T) {
	factory := runtime.NewFactory(runtime.Deps{Registry: runtime.NewRegistry()})
	sess := factory.NewSession(context.Background(), commonruntime.SessionOptions{
		Pipeline: &commonpipeline.Pipeline{Name: "q", Kind: commonpipeline.KindQuery, Mode: commonpipeline.ModeSync},
	})
	if err := sess.Sleep(time.Millisecond); err == nil {
		t.Fatal("expected Sleep without hook to fail")
	}
	if _, _, err := sess.WaitEvent("ev", "", time.Millisecond); err == nil {
		t.Fatal("expected WaitEvent without hook to fail")
	}
}
