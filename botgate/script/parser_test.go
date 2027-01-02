package script_test

import (
	"strings"
	"testing"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/script"
)

func TestParseStarlarkKindAndModeValidation(t *testing.T) {
	cases := []struct {
		name     string
		script   string
		wantErr  string
		wantKind commonpipeline.PipelineKind
		wantMode commonpipeline.ExecutionMode
	}{
		{
			name: "missing kind rejected",
			script: `pipeline(name = "no-kind", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: "missing argument for kind",
		},
		{
			name: "invalid kind rejected",
			script: `pipeline(name = "bad-kind", kind = "job", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: `kind="query" or kind="command"`,
		},
		{
			name: "query defaults to sync",
			script: `pipeline(name = "q-default", kind = "query")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: commonpipeline.KindQuery,
			wantMode: commonpipeline.ModeSync,
		},
		{
			name: "query explicit sync allowed",
			script: `pipeline(name = "q-sync", kind = "query", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: commonpipeline.KindQuery,
			wantMode: commonpipeline.ModeSync,
		},
		{
			name: "query async rejected",
			script: `pipeline(name = "q-async", kind = "query", mode = "async")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: `query pipeline must use mode="sync"`,
		},
		{
			name: "command missing mode rejected",
			script: `pipeline(name = "c-nomode", kind = "command")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: `command pipeline must declare mode="sync" or mode="async"`,
		},
		{
			name: "command sync allowed",
			script: `pipeline(name = "c-sync", kind = "command", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: commonpipeline.KindCommand,
			wantMode: commonpipeline.ModeSync,
		},
		{
			name: "command async allowed",
			script: `pipeline(name = "c-async", kind = "command", mode = "async")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: commonpipeline.KindCommand,
			wantMode: commonpipeline.ModeAsync,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := script.ParseStarlark(tc.name+".star", tc.script)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if p.Kind != tc.wantKind || p.Mode != tc.wantMode {
				t.Fatalf("got (%s, %s), want (%s, %s)", p.Kind, p.Mode, tc.wantKind, tc.wantMode)
			}
		})
	}
}

func TestParseStarlarkCallLimits(t *testing.T) {
	p, err := script.ParseStarlark("lim.star", `pipeline(
    name = "lim",
    kind = "command",
    mode = "sync",
    max_depth = 3,
    max_calls = -1,
)
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if p.MaxDepth == nil || *p.MaxDepth != 3 {
		t.Fatalf("expected MaxDepth=3, got %v", p.MaxDepth)
	}
	if p.MaxCalls == nil || *p.MaxCalls != -1 {
		t.Fatalf("expected MaxCalls=-1, got %v", p.MaxCalls)
	}

	if _, err := script.ParseStarlark("bad.star", `pipeline(
    name = "bad",
    kind = "query",
    max_depth = -2,
)
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}
`); err == nil || !strings.Contains(err.Error(), "max_depth must be >= -1") {
		t.Fatalf("expected max_depth validation error, got %v", err)
	}
}

func TestStrictStageOrderAndPrefixes(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr string
	}{
		{
			name: "typo prefix rejected",
			src: `pipeline(name = "typo", kind = "command", mode = "sync")
def gaurd_auth(ctx, inputs): return True
def run_main(ctx, inputs): return {}`,
			wantErr: "must use prefix guard_, run_, or helper_",
		},
		{
			name: "run without leading guard rejected",
			src: `pipeline(name = "noguard", kind = "command", mode = "sync")
def run(ctx, inputs): return {}`,
			wantErr: "expected guard* stage before",
		},
		{
			name: "two consecutive guards rejected",
			src: `pipeline(name = "two-g", kind = "command", mode = "sync")
def guard_1(ctx, inputs): return True
def guard_2(ctx, inputs): return True
def run_1(ctx, inputs): return {}`,
			wantErr: "expected run* stage after",
		},
		{
			name: "trailing guard without run rejected",
			src: `pipeline(name = "trail-g", kind = "command", mode = "sync")
def guard_1(ctx, inputs): return True`,
			wantErr: "must be followed by a run* stage",
		},
		{
			name: "helper before stage rejected",
			src: `pipeline(name = "h-first", kind = "command", mode = "sync")
def helper_x(): return 1
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: "cannot appear after helper_*",
		},
		{
			name: "query with multiple pairs rejected",
			src: `pipeline(name = "q-multi", kind = "query")
def guard_1(ctx, inputs): return True
def run_1(ctx, inputs): return {}
def guard_2(ctx, inputs): return True
def run_2(ctx, inputs): return {}`,
			wantErr: "query pipeline must have exactly one guard* -> run* stage pair",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := script.ParseStarlark(tc.name+".star", tc.src); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	validSrc := `pipeline(name = "multi", kind = "command", mode = "sync")
def guard_first(ctx, inputs):
    return True
def run_first(ctx, inputs):
    return {}
def guard_second(ctx, inputs):
    return True
def run_second(ctx, inputs):
    return {"tag": helper_tag("1")}
def helper_tag(x):
    return "v-" + x
`
	p, err := script.ParseStarlark("multi.star", validSrc)
	if err != nil {
		t.Fatalf("parse valid multi-stage: %v", err)
	}
	want := []commonpipeline.PipelineStage{
		{Name: "guard_first", Kind: commonpipeline.StageGuard},
		{Name: "run_first", Kind: commonpipeline.StageRun},
		{Name: "guard_second", Kind: commonpipeline.StageGuard},
		{Name: "run_second", Kind: commonpipeline.StageRun},
	}
	if len(p.Stages) != len(want) {
		t.Fatalf("stages=%v, want %v", p.Stages, want)
	}
	for i := range want {
		if p.Stages[i] != want[i] {
			t.Fatalf("stage[%d]=%v, want %v", i, p.Stages[i], want[i])
		}
	}
}

func TestParseStarlarkDescription(t *testing.T) {
	withDesc, err := script.ParseStarlark("desc.star", `pipeline(
    name = "desc-demo",
    kind = "query",
    mode = "sync",
    description = "Demo description",
)
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}
`)
	if err != nil {
		t.Fatalf("parse with description: %v", err)
	}
	if withDesc.Description != "Demo description" {
		t.Fatalf("got description %q, want %q", withDesc.Description, "Demo description")
	}

	withoutDesc, err := script.ParseStarlark("nodesc.star", `pipeline(
    name = "nodesc-demo",
    kind = "query",
)
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}
`)
	if err != nil {
		t.Fatalf("parse without description: %v", err)
	}
	if withoutDesc.Description != "" {
		t.Fatalf("expected empty description, got %q", withoutDesc.Description)
	}
}
