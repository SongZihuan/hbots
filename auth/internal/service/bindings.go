package service

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// ChannelBinding 表示外部渠道账号与内部用户的绑定关系。
type ChannelBinding struct {
	Channel    string    `json:"channel"`
	ExternalID string    `json:"external_id"`
	UserID     string    `json:"user_id"`
	CreatedAt  time.Time `json:"created_at"`
}

// ChannelIssuer 返回指定渠道对应的票据签发方标识。
func ChannelIssuer(channel string) string {
	return "channel:" + strings.TrimSpace(channel)
}

// PutChannelBinding 创建或覆盖外部渠道账号与内部用户的绑定关系。
func (s *Service) PutChannelBinding(channel, externalID, userID string) error {
	channel, externalID, userID, err := normalizeBinding(channel, externalID, userID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return err
	}
	if s.userIndex(userID) < 0 {
		return fmt.Errorf("user not found")
	}
	_, err = s.db.Exec(`INSERT INTO channel_bindings (channel, external_id, user_id, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(channel, external_id) DO UPDATE SET user_id=excluded.user_id, created_at=excluded.created_at`,
		channel, externalID, userID, formatTime(time.Now().UTC()))
	return err
}

// GetChannelBinding 查询指定外部渠道账号的绑定记录。
func (s *Service) GetChannelBinding(channel, externalID string) (*ChannelBinding, error) {
	channel, externalID, err := normalizeBindingKey(channel, externalID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	return s.getChannelBindingLocked(channel, externalID)
}

// DeleteChannelBinding 删除指定外部渠道账号的绑定记录。
func (s *Service) DeleteChannelBinding(channel, externalID string) error {
	channel, externalID, err := normalizeBindingKey(channel, externalID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return err
	}
	res, err := s.db.Exec(`DELETE FROM channel_bindings WHERE channel = ? AND external_id = ?`, channel, externalID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("binding not found")
	}
	return nil
}

// IssueBoundPipelineToken 按渠道绑定为目标流水线签发请求人身份的签名票据。
func (s *Service) IssueBoundPipelineToken(channel, externalID, pipeline string, inputs map[string]any) (string, error) {
	channel, externalID, err := normalizeBindingKey(channel, externalID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(pipeline) == "" {
		return "", fmt.Errorf("pipeline is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return "", err
	}
	binding, err := s.getChannelBindingLocked(channel, externalID)
	if err != nil {
		return "", err
	}
	i := s.userIndex(binding.UserID)
	if i < 0 {
		return "", fmt.Errorf("bound user not found")
	}
	user := s.state.Users[i]
	if user.Status != StatusActive {
		return "", fmt.Errorf("bound user is disabled")
	}
	params, err := CanonicalInputParams(inputs)
	if err != nil {
		return "", err
	}
	signed, err := s.issueSignedContext(user, RequestContext{Action: pipeline, Params: params, RequestedAt: time.Now().UTC()}, ChannelIssuer(channel), CapacityRequester)
	if err != nil {
		return "", err
	}
	return EncodeSignedContext(signed)
}

// getChannelBindingLocked 在持有锁时从数据库读取单条渠道绑定。
func (s *Service) getChannelBindingLocked(channel, externalID string) (*ChannelBinding, error) {
	var rec ChannelBinding
	var created string
	err := s.db.QueryRow(`SELECT channel, external_id, user_id, created_at FROM channel_bindings WHERE channel = ? AND external_id = ?`, channel, externalID).
		Scan(&rec.Channel, &rec.ExternalID, &rec.UserID, &created)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("binding not found")
	}
	if err != nil {
		return nil, err
	}
	rec.CreatedAt, err = parseTime(created)
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// normalizeBinding 规范化并校验渠道、外部 ID 与用户 ID。
func normalizeBinding(channel, externalID, userID string) (string, string, string, error) {
	channel, externalID, err := normalizeBindingKey(channel, externalID)
	if err != nil {
		return "", "", "", err
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return "", "", "", fmt.Errorf("user_id is required")
	}
	return channel, externalID, userID, nil
}

// normalizeBindingKey 规范化并校验渠道名与外部账号 ID。
func normalizeBindingKey(channel, externalID string) (string, string, error) {
	channel, externalID = strings.TrimSpace(channel), strings.TrimSpace(externalID)
	if channel == "" || externalID == "" {
		return "", "", fmt.Errorf("channel and external_id are required")
	}
	return channel, externalID, nil
}
