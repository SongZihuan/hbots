package script_test

import (
	"errors"
	"time"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/botgate/script"
)

type stubRuntime struct {
	runID         string
	pipelineName  string
	stageName     string
	kind          commonpipeline.PipelineKind
	mode          commonpipeline.ExecutionMode
	allowedTypes  []string
	runnerSecrets map[string]string
	runnerVars    map[string]string

	lastBindingType string
	lastQueryName   string
	lastQueryInputs map[string]any
	lastQuerySec    map[string]string
	lastCmdName     string
	lastCmdInputs   map[string]any
	lastCmdSec      map[string]string
}

func newStubRuntime(p *commonpipeline.Pipeline) *stubRuntime {
	return &stubRuntime{
		runID:         "run-1",
		pipelineName:  p.Name,
		kind:          p.Kind,
		mode:          p.Mode,
		runnerSecrets: map[string]string{},
		runnerVars:    map[string]string{},
	}
}

func (s *stubRuntime) RunID() string        { return s.runID }
func (s *stubRuntime) PipelineName() string { return s.pipelineName }
func (s *stubRuntime) StageName() string    { return s.stageName }
func (s *stubRuntime) PipelineKind() commonpipeline.PipelineKind {
	if s.kind != "" {
		return s.kind
	}
	return commonpipeline.KindQuery
}
func (s *stubRuntime) ExecutionMode() commonpipeline.ExecutionMode {
	if s.mode != "" {
		return s.mode
	}
	return commonpipeline.ModeSync
}
func (s *stubRuntime) Log(string) error { return nil }
func (s *stubRuntime) GetVar(ns, key string) (string, error) {
	if ns == "runner" {
		if v, ok := s.runnerVars[key]; ok {
			return v, nil
		}
	}
	return "", errors.New("var not set")
}
func (s *stubRuntime) SetRunnerVar(key, val string) error {
	s.runnerVars[key] = val
	return nil
}
func (s *stubRuntime) CallBinding(stepType string, _ map[string]any, _ commonpipeline.PipelineKind, _ commonpipeline.ExecutionMode) (map[string]any, error) {
	s.lastBindingType = stepType
	return map[string]any{"called": stepType}, nil
}
func (s *stubRuntime) Query(name string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	s.lastQueryName = name
	s.lastQueryInputs = inputs
	s.lastQuerySec = secrets
	return map[string]any{"ok": true}, nil
}
func (s *stubRuntime) Command(name string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	s.lastCmdName = name
	s.lastCmdInputs = inputs
	s.lastCmdSec = secrets
	return map[string]any{"run_id": "r-sub", "status": "completed"}, nil
}
func (s *stubRuntime) FilterRunnerSecrets(keys []string) map[string]string {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := s.runnerSecrets[k]; ok {
			out[k] = v
		}
	}
	return out
}
func (s *stubRuntime) Sleep(time.Duration) error { return nil }
func (s *stubRuntime) WaitEvent(string, string, time.Duration) (map[string]any, bool, error) {
	return nil, false, nil
}
func (s *stubRuntime) ListBindingTypes(commonpipeline.PipelineKind, commonpipeline.ExecutionMode) []string {
	return s.allowedTypes
}

var _ commonruntime.Runtime = (*stubRuntime)(nil)

func runSingle(p *commonpipeline.Pipeline, stageName string, kind commonpipeline.StageKind, inputs map[string]any, rt commonruntime.Runtime) (map[string]any, error) {
	res, err := script.RunStarlarkStage(p, commonpipeline.PipelineStage{Name: stageName, Kind: kind}, inputs, rt)
	if err != nil {
		return nil, err
	}
	return res.Output, nil
}
