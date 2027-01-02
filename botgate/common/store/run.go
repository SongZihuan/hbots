package store

import (
	"context"

	"github.com/SongZihuan/hbots/botgate/common/pipeline"
)

// RunStore 定义 runs 运行记录表的持久化读写接口。
// 内核仅维护 runs 实体，其余业务数据归属各独立插件模块。
type RunStore interface {
	CreateRun(ctx context.Context, run *pipeline.Run) error
	GetRun(ctx context.Context, id string) (*pipeline.Run, error)
	UpdateRunStatus(ctx context.Context, id string, status pipeline.RunStatus, errMsg string) error
}
