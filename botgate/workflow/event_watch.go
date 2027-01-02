package workflow

import (
	"context"
	"time"
)

// SignalEvent 是工作流等待外部事件时使用的信号名称。
const SignalEvent = "event.received"

// Event 表示路由给等待中工作流的外部事件或系统信号。
type Event struct {
	Name     string         `json:"name"`
	MatchKey string         `json:"match_key"`
	Payload  map[string]any `json:"payload,omitempty"`
}

// MatchEvent 按事件名与匹配键查找等待中的运行并投递信号，返回成功唤醒数量。
func (r *Runner) MatchEvent(event Event) int {
	ctx := context.Background()
	runIDs, err := r.findRunsByEventWatch(ctx, event.Name, event.MatchKey)
	if err != nil {
		return 0
	}
	matched := 0
	for _, id := range runIDs {
		if err := r.client.SignalWorkflow(ctx, id, SignalEvent, event.Payload); err == nil {
			matched++
		}
	}
	return matched
}

// registerEventWatch 在 workflows.db 的 event_watches 表中登记或更新等待记录。
func (r *Runner) registerEventWatch(ctx context.Context, runID, eventName, matchKey string) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO event_watches (run_id, event_name, match_key, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET event_name = excluded.event_name, match_key = excluded.match_key
	`, runID, eventName, matchKey, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// deleteEventWatch 从 event_watches 表中移除指定运行的等待记录。
func (r *Runner) deleteEventWatch(ctx context.Context, runID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM event_watches WHERE run_id = ?`, runID)
	return err
}

// findRunsByEventWatch 查询正在等待指定 (eventName, matchKey) 的全部运行 ID。
func (r *Runner) findRunsByEventWatch(ctx context.Context, eventName, matchKey string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT run_id FROM event_watches WHERE event_name = ? AND match_key = ?`, eventName, matchKey)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var runIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		runIDs = append(runIDs, id)
	}
	return runIDs, rows.Err()
}

// HasEventWatch 报告是否存在针对 (eventName, matchKey) 的等待中运行。
func (r *Runner) HasEventWatch(ctx context.Context, eventName, matchKey string) bool {
	ids, err := r.findRunsByEventWatch(ctx, eventName, matchKey)
	return err == nil && len(ids) > 0
}
