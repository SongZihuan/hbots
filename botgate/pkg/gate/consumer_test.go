package gate_test

import (
	"context"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

func TestGateIsStdlibInboundContract(t *testing.T) {
	t.Parallel()

	var inbound gate.Gate = stdlibGate{}
	res, err := inbound.Query(context.Background(), gate.ExecuteRequest{PipelineName: "ping"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if res.Status != gate.RunCompleted {
		t.Fatalf("unexpected status %q", res.Status)
	}

	res, err = inbound.Command(context.Background(), gate.ExecuteRequest{PipelineName: "echo"})
	if err != nil {
		t.Fatalf("Command: %v", err)
	}
	if res.Output["ok"] != true {
		t.Fatalf("unexpected output %#v", res.Output)
	}
}

type stdlibGate struct{}

func (stdlibGate) Query(context.Context, gate.ExecuteRequest) (*gate.ExecuteResult, error) {
	return &gate.ExecuteResult{Status: gate.RunCompleted, Output: map[string]any{"ok": true}}, nil
}

func (stdlibGate) Command(context.Context, gate.ExecuteRequest) (*gate.ExecuteResult, error) {
	return &gate.ExecuteResult{Status: gate.RunCompleted, Output: map[string]any{"ok": true}}, nil
}
