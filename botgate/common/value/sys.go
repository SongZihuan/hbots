package value

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/contract"
)

// SysValues 构建 Starlark 与 Step 共享的标准只读 sys 命名空间映射。
func SysValues(runID, pipeline, stage, actorID string) map[string]string {
	return map[string]string{
		"run_id":   runID,
		"pipeline": pipeline,
		"stage":    stage,
		"actor_id": actorID,
	}
}

// LookupSys 返回只读 sys 命名空间中的键值；键不存在时返回错误。
func LookupSys(sys map[string]string, key string) (string, error) {
	if val, ok := sys[key]; ok {
		return val, nil
	}
	return "", fmt.Errorf("sys %q not set", key)
}

// sysOverlay 在底层 ValueResolver 上叠加只读的 sys 命名空间。
type sysOverlay struct {
	inner contract.ValueResolver
	sys   map[string]string
}

// Get 优先从只读 sys 映射中取值，其余命名空间委托给底层解析器。
func (s sysOverlay) Get(ctx context.Context, namespace, key string) (string, error) {
	if namespace == SysNamespace {
		return LookupSys(s.sys, key)
	}
	if s.inner == nil {
		return "", fmt.Errorf("value provider not configured for namespace %q", namespace)
	}
	return s.inner.Get(ctx, namespace, key)
}

// AttachSys 在底层 ValueResolver 上叠加只读的 sys 命名空间，不暴露写入接口。
func AttachSys(inner contract.ValueResolver, sys map[string]string) contract.ValueResolver {
	return sysOverlay{inner: inner, sys: copySys(sys)}
}

// ActorIDFromState 从 Run 元数据或 vars.runner["actor_id"] 中提取当前运行的 actor_id。
func ActorIDFromState(ctx context.Context, state *contract.StepState) string {
	if state == nil {
		return ""
	}
	if state.Run != nil && state.Run.ActorID != "" {
		return state.Run.ActorID
	}
	if state.Vars != nil {
		if actor, err := state.Vars.Get(ctx, RunNamespace, "actor_id"); err == nil {
			return actor
		}
	}
	return ""
}

// SysFromState 基于 StepState 与流水线/阶段名称构建 sys 元数据映射。
func SysFromState(ctx context.Context, state *contract.StepState, pipelineName, stage string) map[string]string {
	runID := ""
	if state != nil && state.Run != nil {
		runID = state.Run.ID
		if pipelineName == "" {
			pipelineName = state.Run.PipelineName
		}
	}
	return SysValues(runID, pipelineName, stage, ActorIDFromState(ctx, state))
}

// copySys 返回 sys 映射的浅拷贝，防止外部修改影响已叠加视图。
func copySys(sys map[string]string) map[string]string {
	out := make(map[string]string, len(sys))
	for k, v := range sys {
		out[k] = v
	}
	return out
}
