package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
)

// CreateRun 向 runs 表插入一条新的运行记录。
func (s *SQLiteStore) CreateRun(ctx context.Context, run *commonpipeline.Run) error {
	inputsJSON, err := json.Marshal(nonNilAnyMap(run.Inputs))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO runs (id, pipeline_name, actor_id, inputs, status, error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, run.ID, run.PipelineName, run.ActorID, string(inputsJSON),
		string(run.Status), run.Error, run.CreatedAt.Format(time.RFC3339Nano), run.UpdatedAt.Format(time.RFC3339Nano))
	return err
}

// GetRun 按主键 ID 查询运行记录；不存在时返回 common/pipeline.ErrNotFound。
func (s *SQLiteStore) GetRun(ctx context.Context, id string) (*commonpipeline.Run, error) {
	var (
		r          commonpipeline.Run
		inputsJSON string
		statusStr  string
		createdStr string
		updatedStr string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, pipeline_name, actor_id, inputs, status, error, created_at, updated_at
		FROM runs WHERE id = ?`, id).Scan(
		&r.ID, &r.PipelineName, &r.ActorID, &inputsJSON, &statusStr, &r.Error, &createdStr, &updatedStr)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, commonpipeline.ErrNotFound
		}
		return nil, err
	}
	r.Status = commonpipeline.RunStatus(statusStr)
	dec := json.NewDecoder(strings.NewReader(inputsJSON))
	dec.UseNumber()
	_ = dec.Decode(&r.Inputs)
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	r.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return &r, nil
}

// UpdateRunStatus 更新指定运行记录的状态、错误信息与更新时间。
func (s *SQLiteStore) UpdateRunStatus(ctx context.Context, id string, status commonpipeline.RunStatus, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE runs SET status = ?, error = ?, updated_at = ? WHERE id = ?
	`, string(status), errMsg, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

// nonNilAnyMap 将 nil 映射归一化为空映射，避免序列化为 JSON null。
func nonNilAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
