package flow

import (
	"context"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
)

// preFlightResult 携带异步启动前同步执行前置 guard_* 阶段产出的状态快照。
type preFlightResult struct {
	nextStage  int
	runVars    map[string]string
	runSecrets map[string]string
}

// runPreFlightGuards 在启动持久化异步流水线前同步执行开头连续的 guard_* 阶段，
// 实现快速失败预检并保留预检阶段写入的 runner 变量与密钥。
func (e *Engine) runPreFlightGuards(ctx context.Context, pipe *commonpipeline.Pipeline, inputs map[string]any, initialSecrets map[string]string) (*preFlightResult, error) {
	guardCount := pipe.LeadingGuardCount()
	if guardCount == 0 {
		return &preFlightResult{
			nextStage:  0,
			runSecrets: copySecrets(initialSecrets),
		}, nil
	}
	sess := e.runtime.NewSession(ctx, commonruntime.SessionOptions{
		Pipeline:       pipe,
		Mode:           commonpipeline.ModeSync,
		Inputs:         inputs,
		InitialSecrets: initialSecrets,
		Hooks:          syncWaitHooks(),
	})
	if _, err := e.runStages(pipe, inputs, sess, 0, guardCount); err != nil {
		return nil, err
	}
	return &preFlightResult{
		nextStage:  guardCount,
		runVars:    sess.RunVarsSnapshot(),
		runSecrets: sess.RunSecretsSnapshot(),
	}, nil
}

// copySecrets 返回密钥映射的浅拷贝；输入为空时返回 nil。
func copySecrets(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
