// Package service implements the generic approval ticket state machine without
// any contract, plugin, botgate, hbots, or sibling subsystem dependencies.
package service

import (
	"fmt"
	"strings"
)

const (
	StatusPending, StatusApproved, StatusRejected = "pending", "approved", "rejected"
	eventApproved, eventRejected, timeLayout      = "ticket.approved", "ticket.rejected", "2006-01-02T15:04:05.000000000Z"
	selectTicket                                  = `SELECT id, approver_role, summary, snapshot, status, decided_by, decision_note, created_at, updated_at FROM tickets`
)

// Config is the pure Go configuration for the ticket service.
type Config struct{ DBPath string }

// Validate checks ticket configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}
