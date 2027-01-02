package flow

import (
	"context"
	"time"

	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
)

// MatchEvent 按事件名与匹配键查找等待中的运行并投递信号，返回成功唤醒数量。
func (e *Engine) MatchEvent(event commonflow.Event) int {
	if e.client == nil || e.db == nil {
		return 0
	}
	ctx := context.Background()
	runIDs, err := e.findRunsByEventWatch(ctx, event.Name, event.MatchKey)
	if err != nil {
		return 0
	}
	matched := 0
	for _, id := range runIDs {
		if err := e.client.SignalWorkflow(ctx, id, commonflow.SignalEvent, event.Payload); err == nil {
			matched++
		}
	}
	return matched
}

// registerEventWatch 在 workflows.db 的 event_watches 表中登记或更新等待记录。
func (e *Engine) registerEventWatch(ctx context.Context, runID, eventName, matchKey string) error {
	_, err := e.db.ExecContext(ctx, `
		INSERT INTO event_watches (run_id, event_name, match_key, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET event_name = excluded.event_name, match_key = excluded.match_key
	`, runID, eventName, matchKey, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// deleteEventWatch 从 event_watches 表中移除指定运行的等待记录。
func (e *Engine) deleteEventWatch(ctx context.Context, runID string) error {
	_, err := e.db.ExecContext(ctx, `DELETE FROM event_watches WHERE run_id = ?`, runID)
	return err
}

// findRunsByEventWatch 查询正在等待指定 (eventName, matchKey) 的全部运行 ID。
func (e *Engine) findRunsByEventWatch(ctx context.Context, eventName, matchKey string) ([]string, error) {
	rows, err := e.db.QueryContext(ctx, `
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
func (e *Engine) HasEventWatch(ctx context.Context, eventName, matchKey string) bool {
	if e.db == nil {
		return false
	}
	ids, err := e.findRunsByEventWatch(ctx, eventName, matchKey)
	return err == nil && len(ids) > 0
}
