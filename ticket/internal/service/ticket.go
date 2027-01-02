package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Create 记录一条携带隔离快照副本的待审批工单。
func (s *Service) Create(approverRole, summary string, snapshot map[string]any) (*Ticket, error) {
	if approverRole = strings.TrimSpace(approverRole); approverRole == "" {
		return nil, fmt.Errorf("approver_role is required")
	}
	id, err := randomHex(8)
	if err != nil {
		return nil, fmt.Errorf("create ticket")
	}
	snap, err := cloneMap(snapshot)
	if err != nil {
		return nil, fmt.Errorf("snapshot is not serializable")
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return nil, fmt.Errorf("snapshot is not serializable")
	}
	now := time.Now().UTC()
	item := Ticket{ID: id, ApproverRole: approverRole, Summary: strings.TrimSpace(summary), Snapshot: snap, Status: StatusPending, CreatedAt: now, UpdatedAt: now}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`INSERT INTO tickets(id, approver_role, summary, snapshot, status, decided_by, decision_note, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		item.ID, item.ApproverRole, item.Summary, string(raw), item.Status, "", "", now.Format(timeLayout), now.Format(timeLayout)); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := cloneTicket(item)
	return &out, nil
}

// Get 返回指定 ID 工单的隔离副本。
func (s *Service) Get(id string) (*Ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, err := scanTicket(s.db.QueryRow(selectTicket+` WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("ticket not found")
	}
	if err != nil {
		return nil, err
	}
	out := cloneTicket(item)
	return &out, nil
}

// List 按状态与/或审批角色过滤工单；空过滤条件匹配全部记录。
func (s *Service) List(status, approverRole string) ([]Ticket, error) {
	status, approverRole = strings.TrimSpace(status), strings.TrimSpace(approverRole)
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(selectTicket+` WHERE (? = '' OR status = ?) AND (? = '' OR approver_role = ?) ORDER BY created_at, id`, status, status, approverRole, approverRole)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]Ticket, 0)
	for rows.Next() {
		item, err := scanTicket(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cloneTicket(item))
	}
	return out, rows.Err()
}

// Approve 将待审批工单标记为已批准并发布 ticket.approved 事件。
func (s *Service) Approve(ctx context.Context, ticketID, actorID string, actorRoles []string, note string) (*Ticket, error) {
	return s.decide(ctx, ticketID, actorID, actorRoles, note, StatusApproved, eventApproved)
}

// Reject 将待审批工单标记为已驳回并发布 ticket.rejected 事件。
func (s *Service) Reject(ctx context.Context, ticketID, actorID string, actorRoles []string, note string) (*Ticket, error) {
	return s.decide(ctx, ticketID, actorID, actorRoles, note, StatusRejected, eventRejected)
}

// decide 在事务内校验待审批状态与审批角色，原子更新工单并发布决策事件。
func (s *Service) decide(ctx context.Context, ticketID, actorID string, actorRoles []string, note, status, event string) (*Ticket, error) {
	if actorID = strings.TrimSpace(actorID); actorID == "" {
		return nil, fmt.Errorf("actor_id is required")
	}
	s.mu.Lock()
	tx, err := s.db.Begin()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	abort := func(err error) (*Ticket, error) {
		_ = tx.Rollback()
		s.mu.Unlock()
		return nil, err
	}
	item, err := scanTicket(tx.QueryRow(selectTicket+` WHERE id = ?`, ticketID))
	if err == sql.ErrNoRows {
		return abort(fmt.Errorf("ticket not found"))
	}
	if err != nil {
		return abort(err)
	}
	if item.Status != StatusPending {
		return abort(fmt.Errorf("ticket is not pending"))
	}
	if !hasRole(actorRoles, item.ApproverRole) {
		return abort(fmt.Errorf("actor role does not match approver_role"))
	}
	now := time.Now().UTC()
	res, err := tx.Exec(`UPDATE tickets SET status=?, decided_by=?, decision_note=?, updated_at=? WHERE id=? AND status=?`, status, actorID, note, now.Format(timeLayout), ticketID, StatusPending)
	if err != nil {
		return abort(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return abort(fmt.Errorf("ticket is not pending"))
	}
	if _, err := tx.Exec(`INSERT INTO ticket_events(ticket_id, name, actor_id, note, created_at) VALUES(?,?,?,?,?)`, ticketID, event, actorID, note, now.Format(timeLayout)); err != nil {
		return abort(err)
	}
	if err := tx.Commit(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	item.Status, item.DecidedBy, item.DecisionNote, item.UpdatedAt = status, actorID, note, now
	out := cloneTicket(item)
	s.mu.Unlock()
	if s.events != nil {
		if err := s.events.Publish(ctx, event, out.ID, eventPayload(out)); err != nil {
			return &out, err
		}
	}
	return &out, nil
}

// hasRole 报告角色列表中是否包含目标审批角色。
func hasRole(roles []string, want string) bool {
	want = strings.TrimSpace(want)
	for _, role := range roles {
		if strings.TrimSpace(role) == want {
			return true
		}
	}
	return false
}

// eventPayload 构造工单决策事件载荷。
func eventPayload(item Ticket) map[string]any {
	return map[string]any{"ticket_id": item.ID, "status": item.Status, "decided_by": item.DecidedBy, "decision_note": item.DecisionNote, "snapshot": mustCloneMap(item.Snapshot)}
}
