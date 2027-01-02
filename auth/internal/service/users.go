package service

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// InitFirstAdmin 在身份库尚无用户时创建首个管理员用户。
func (s *Service) InitFirstAdmin(name string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	if len(s.state.Users) > 0 {
		return nil, fmt.Errorf("auth store already initialized")
	}
	return s.createUserLocked(name, []string{RoleAdmin}, true)
}

// CreateUser 创建新用户；若当前尚无任何用户，则自动赋予管理员角色。
func (s *Service) CreateUser(name string, roles []string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	return s.createUserLocked(name, roles, len(s.state.Users) == 0)
}

// RenameUser 修改指定用户的显示名称。
func (s *Service) RenameUser(id, name string) (*User, error) {
	if name = strings.TrimSpace(name); name == "" {
		return nil, fmt.Errorf("name is required")
	}
	return s.updateUser(id, func(u *User) error { u.Name = name; return nil })
}

// SetRoles 更新指定用户的角色列表，并防止降级最后一个活跃管理员。
func (s *Service) SetRoles(id string, roles []string) (*User, error) {
	norm, err := normalizeRoles(roles)
	if err != nil {
		return nil, err
	}
	return s.updateUser(id, func(u *User) error {
		if lastActiveAdmin(s, u) && !slices.Contains(norm, RoleAdmin) {
			return fmt.Errorf("cannot demote the last active admin")
		}
		u.Roles = norm
		return nil
	})
}

// FreezeUser 冻结指定用户，并防止冻结最后一个活跃管理员。
func (s *Service) FreezeUser(id string) (*User, error) {
	return s.updateUser(id, func(u *User) error {
		if lastActiveAdmin(s, u) {
			return fmt.Errorf("cannot freeze the last active admin")
		}
		u.Status = StatusFrozen
		return nil
	})
}

// UnfreezeUser 解冻指定用户并恢复为活跃状态。
func (s *Service) UnfreezeUser(id string) (*User, error) {
	return s.updateUser(id, func(u *User) error { u.Status = StatusActive; return nil })
}

// ListUsers 返回已存储用户身份的快照，不包含任何令牌材料。
func (s *Service) ListUsers() ([]User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	out := make([]User, len(s.state.Users))
	for i, user := range s.state.Users {
		out[i] = cloneUser(user)
	}
	return out, nil
}

// createUserLocked 在持有写锁的情况下校验并写入新用户记录。
func (s *Service) createUserLocked(name string, roles []string, forceAdmin bool) (*User, error) {
	if name = strings.TrimSpace(name); name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if forceAdmin {
		roles = append(append([]string{}, roles...), RoleAdmin)
	}
	norm, err := normalizeRoles(roles)
	id, idErr := randomHex(8)
	if err != nil || idErr != nil {
		return nil, fmt.Errorf("create user")
	}
	now := time.Now().UTC()
	user := User{ID: id, Name: name, Status: StatusActive, Roles: norm, CreatedAt: now, UpdatedAt: now}
	out := cloneUser(user)
	return &out, s.commitLocked(func() { s.state.Users = append(s.state.Users, user) })
}

// updateUser 在写锁保护下重新加载状态、应用变更并提交至 SQLite。
func (s *Service) updateUser(id string, fn func(*User) error) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	i := s.userIndex(id)
	if i < 0 {
		return nil, fmt.Errorf("user not found")
	}
	next := cloneUser(s.state.Users[i])
	if err := fn(&next); err != nil {
		return nil, err
	}
	next.UpdatedAt = time.Now().UTC()
	out := cloneUser(next)
	return &out, s.commitLocked(func() { s.state.Users[i] = next })
}

// userIndex 在内存快照中查找用户下标，未找到时返回 -1。
func (s *Service) userIndex(id string) int {
	return slices.IndexFunc(s.state.Users, func(u User) bool { return u.ID == id })
}

// lastActiveAdmin 报告 u 是否为当前唯一的活跃管理员。
func lastActiveAdmin(s *Service, u *User) bool {
	if u.Status != StatusActive || !slices.Contains(u.Roles, RoleAdmin) {
		return false
	}
	n := 0
	for _, user := range s.state.Users {
		if user.Status == StatusActive && slices.Contains(user.Roles, RoleAdmin) {
			n++
		}
	}
	return n == 1
}

// reloadLocked 在持有锁时从 SQLite 刷新用户与令牌快照。
func (s *Service) reloadLocked() error {
	if s.db == nil {
		return fmt.Errorf("auth store is closed")
	}
	state, err := loadState(s.db)
	if err != nil {
		return err
	}
	s.state = state
	return nil
}

// commitLocked 应用状态变更函数并将其原子写入 SQLite，失败时回滚内存快照。
func (s *Service) commitLocked(apply func()) error {
	if s.db == nil {
		return fmt.Errorf("auth store is closed")
	}
	prev := cloneState(s.state)
	apply()
	err := saveState(s.db, s.path, s.state)
	if err != nil {
		s.state = prev
	}
	return err
}

// normalizeRoles 去空、去重并排序角色列表，拒绝空列表或空白角色名。
func normalizeRoles(roles []string) ([]string, error) {
	seen, out := map[string]struct{}{}, make([]string, 0, len(roles))
	for _, role := range roles {
		if role = strings.TrimSpace(role); role == "" {
			return nil, fmt.Errorf("role must not be empty")
		}
		if _, ok := seen[role]; !ok {
			seen[role], out = struct{}{}, append(out, role)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("roles must not be empty")
	}
	sort.Strings(out)
	return out, nil
}

// cloneUser 复制用户记录及其角色切片。
func cloneUser(user User) User {
	user.Roles = append([]string{}, user.Roles...)
	return user
}

// cloneState 浅拷贝用户与令牌切片以支持提交失败回滚。
func cloneState(state diskState) diskState {
	return diskState{Users: append([]User{}, state.Users...), Tokens: append([]storedToken{}, state.Tokens...)}
}
