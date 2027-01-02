package opsapi

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/auth"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
)

// DefaultPairTTL 是一次性管理员配对码的默认有效时长。
const DefaultPairTTL = 10 * time.Minute

// pairError 携带 HTTP 状态码的配对业务错误。
type pairError struct {
	status int
	msg    string
}

// Error 返回配对错误提示文案。
func (e *pairError) Error() string { return e.msg }

// 配对管理器的哨兵错误定义。
var (
	// ErrPairNotReady 表示认证服务尚未绑定到配对管理器。
	ErrPairNotReady = &pairError{http.StatusServiceUnavailable, ServiceNotReadyMessage}
	// ErrPairAdminExists 表示已有活跃管理员，拒绝默认引导配对。
	ErrPairAdminExists = &pairError{http.StatusConflict, "当前已存在活跃管理员，默认配对已拒绝；请改用管理员侧的用户创建流程，或使用 --recover <admin> 进行凭据恢复"}
	// ErrPairInvalidCode 表示配对码无效或已过期。
	ErrPairInvalidCode = &pairError{http.StatusUnauthorized, "invalid or expired pairing code"}
	// ErrPairRevokeRequiresRecover 表示 --revoke-old 仅允许配合 --recover 使用。
	ErrPairRevokeRequiresRecover = &pairError{http.StatusBadRequest, "--revoke-old 只能配合 --recover 使用"}
)

// pairEntry 保存单条内存一次性配对码的摘要、过期时间与恢复选项。
type pairEntry struct {
	hash           [sha256.Size]byte
	expiresAt      time.Time
	recoverUserID  string
	revokeOld      bool
	revokedOld     int
	orphanTokenIDs []string
}

// pairToken 保存配对吊销流程所需的令牌元数据。
type pairToken struct {
	ID        string
	CreatedAt time.Time
	Revoked   bool
}

// pairAuth 抽象配对管理器依赖的用户与令牌操作接口。
type pairAuth interface {
	ListUsers() ([]commonopsapi.User, error)
	CreateUser(name string, roles []string) (commonopsapi.User, error)
	IssueToken(userID string) (string, pairToken, error)
	ListTokens(userID string) ([]pairToken, error)
	RevokeToken(id string) error
}

// PairManager 仅在内存中保存一次性配对码摘要，负责签发与兑换管理员凭据。
type PairManager struct {
	mu                     sync.Mutex
	auth                   pairAuth
	entries                []pairEntry
	pendingBootstrapUserID string
	ttl                    time.Duration
	now                    func() time.Time
}

// NewPairManager 创建一个新的内存配对码管理器。
func NewPairManager() *PairManager {
	return &PairManager{ttl: DefaultPairTTL, now: func() time.Time { return time.Now().UTC() }}
}

// BindAuth 绑定或解绑底层 auth.Service；传 nil 时清空已签发的内存配对码。
func (p *PairManager) BindAuth(svc *auth.Service) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pendingBootstrapUserID = ""
	if svc == nil {
		p.auth = nil
		p.entries = nil
		return
	}
	p.auth = authServiceAdapter{svc: svc}
}

// Issue 生成一个一次性配对码并在内存中保存其 SHA-256 摘要。
func (p *PairManager) Issue(req commonopsapi.PairIssueRequest) (commonopsapi.PairIssueResponse, error) {
	target := strings.TrimSpace(req.Recover)
	if req.RevokeOld && target == "" {
		return commonopsapi.PairIssueResponse{}, ErrPairRevokeRequiresRecover
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	users, err := p.listUsersLocked()
	if err != nil {
		return commonopsapi.PairIssueResponse{}, err
	}
	res := commonopsapi.PairIssueResponse{Mode: "bootstrap", RevokeOld: req.RevokeOld}
	if target == "" {
		if _, _, err := p.bootstrapTargetLocked(users); err != nil {
			return commonopsapi.PairIssueResponse{}, err
		}
	} else if u, err := resolveActiveAdmin(users, target); err != nil {
		return commonopsapi.PairIssueResponse{}, err
	} else {
		res.Mode, res.UserID, res.UserName = "recover", u.ID, u.Name
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return commonopsapi.PairIssueResponse{}, err
	}
	now := p.now()
	res.Code, res.ExpiresAt = hex.EncodeToString(raw), now.Add(p.ttl)
	p.entries = slices.DeleteFunc(p.entries, func(e pairEntry) bool { return !now.Before(e.expiresAt) })
	if len(p.entries) >= 16 {
		p.entries = p.entries[1:]
	}
	p.entries = append(p.entries, pairEntry{hash: sha256.Sum256([]byte(res.Code)), expiresAt: res.ExpiresAt, recoverUserID: res.UserID, revokeOld: req.RevokeOld})
	return res, nil
}

// Redeem 校验并消费一次性配对码，返回新签发的管理员令牌。
func (p *PairManager) Redeem(req commonopsapi.PairRedeemRequest) (commonopsapi.PairRedeemResponse, error) {
	code := strings.TrimSpace(req.Code)
	if code == "" {
		return commonopsapi.PairRedeemResponse{}, ErrPairInvalidCode
	}
	digest := sha256.Sum256([]byte(code))
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.auth == nil {
		return commonopsapi.PairRedeemResponse{}, ErrPairNotReady
	}
	idx := p.lookupLocked(digest, p.now())
	if idx < 0 {
		return commonopsapi.PairRedeemResponse{}, ErrPairInvalidCode
	}
	entry := &p.entries[idx]
	users, err := p.listUsersLocked()
	if err != nil {
		return commonopsapi.PairRedeemResponse{}, err
	}
	target, err := p.resolveRedeemTargetLocked(users, entry.recoverUserID, req.Name)
	if err != nil {
		return commonopsapi.PairRedeemResponse{}, err
	}
	var oldTokens []pairToken
	if entry.revokeOld {
		oldTokens, err = p.auth.ListTokens(target.ID)
		if err != nil {
			return commonopsapi.PairRedeemResponse{}, err
		}
	}
	plain, info, err := p.auth.IssueToken(target.ID)
	if err != nil {
		return commonopsapi.PairRedeemResponse{}, err
	}
	revoked := 0
	if entry.revokeOld {
		for _, tok := range oldTokens {
			if tok.Revoked || tok.ID == info.ID {
				continue
			}
			if err := p.auth.RevokeToken(tok.ID); err != nil {
				entry.revokedOld += revoked
				if rerr := p.auth.RevokeToken(info.ID); rerr != nil {
					entry.orphanTokenIDs = append(entry.orphanTokenIDs, info.ID)
				}
				return commonopsapi.PairRedeemResponse{}, err
			}
			if !slices.Contains(entry.orphanTokenIDs, tok.ID) {
				revoked++
			}
		}
	}
	totalRevoked := entry.revokedOld + revoked
	if entry.recoverUserID == "" {
		p.pendingBootstrapUserID = ""
		p.entries = slices.DeleteFunc(p.entries, func(e pairEntry) bool { return e.recoverUserID == "" })
	} else {
		p.entries = slices.Delete(p.entries, idx, idx+1)
	}
	return commonopsapi.PairRedeemResponse{User: target, Token: plain, TokenID: info.ID, CreatedAt: info.CreatedAt, RevokedOldTokens: totalRevoked}, nil
}

// lookupLocked 在持有锁时清理过期项并以常量时间匹配配对码摘要。
func (p *PairManager) lookupLocked(digest [sha256.Size]byte, now time.Time) int {
	p.entries = slices.DeleteFunc(p.entries, func(e pairEntry) bool { return !now.Before(e.expiresAt) })
	matched, dummy := -1, [sha256.Size]byte{}
	if len(p.entries) == 0 {
		_ = subtle.ConstantTimeCompare(digest[:], dummy[:])
	}
	for i := range p.entries {
		if subtle.ConstantTimeCompare(p.entries[i].hash[:], digest[:]) == 1 {
			matched = i
		}
	}
	return matched
}

// resolveRedeemTargetLocked 确定配对兑换应作用的目标管理员账号。
func (p *PairManager) resolveRedeemTargetLocked(users []commonopsapi.User, recoverUserID, reqName string) (commonopsapi.User, error) {
	if recoverUserID != "" {
		return resolveActiveAdmin(users, recoverUserID)
	}
	target, reuse, err := p.bootstrapTargetLocked(users)
	if err != nil || reuse {
		return target, err
	}
	name := strings.TrimSpace(reqName)
	if name == "" {
		name = "admin"
	}
	target, err = p.auth.CreateUser(name, []string{"admin"})
	if err != nil {
		return commonopsapi.User{}, err
	}
	p.pendingBootstrapUserID = target.ID
	return target, nil
}

// bootstrapTargetLocked 校验是否允许执行首次引导配对或复用未领令牌的待定管理员。
func (p *PairManager) bootstrapTargetLocked(users []commonopsapi.User) (commonopsapi.User, bool, error) {
	var only commonopsapi.User
	activeCount := 0
	for _, u := range users {
		if isActiveAdmin(u) {
			activeCount++
			only = u
		}
	}
	if activeCount == 0 {
		p.pendingBootstrapUserID = ""
		return commonopsapi.User{}, false, nil
	}
	if activeCount == 1 && p.pendingBootstrapUserID != "" && only.ID == p.pendingBootstrapUserID {
		tokens, err := p.auth.ListTokens(only.ID)
		if err != nil {
			return commonopsapi.User{}, false, err
		}
		if len(tokens) == 0 {
			return only, true, nil
		}
	}
	p.pendingBootstrapUserID = ""
	return commonopsapi.User{}, false, ErrPairAdminExists
}

// HandleControlIssue 处理本机控制面 POST /pair 配对码签发请求。
func (p *PairManager) HandleControlIssue(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req commonopsapi.PairIssueRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeOpsErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	res, err := p.Issue(req)
	writePairResponse(w, res, err, false)
}

// HandleOpsRedeem 处理远程 POST /v1/ops/pair 配对码兑换请求。
func (p *PairManager) HandleOpsRedeem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req commonopsapi.PairRedeemRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeOpsErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		writeOpsErr(w, http.StatusBadRequest, "pairing code is required")
		return
	}
	res, err := p.Redeem(req)
	writePairResponse(w, res, err, true)
}

// writePairResponse 将配对操作结果或错误映射为 HTTP JSON 响应。
func writePairResponse(w http.ResponseWriter, res any, err error, hideInternal bool) {
	if err == nil {
		writeJSON(w, http.StatusOK, res)
		return
	}
	var pe *pairError
	if errors.As(err, &pe) {
		writeOpsErr(w, pe.status, pe.msg)
		return
	}
	msg := err.Error()
	if hideInternal {
		msg = "pairing failed"
	}
	writeOpsErr(w, http.StatusInternalServerError, msg)
}

// listUsersLocked 在持有锁时查询全部用户列表。
func (p *PairManager) listUsersLocked() ([]commonopsapi.User, error) {
	if p.auth == nil {
		return nil, ErrPairNotReady
	}
	return p.auth.ListUsers()
}

// authServiceAdapter 将 *auth.Service 适配为 [pairAuth]。
type authServiceAdapter struct{ svc *auth.Service }

// ListUsers 查询全部用户并转换为 Ops 传输对象。
func (a authServiceAdapter) ListUsers() ([]commonopsapi.User, error) {
	raw, err := a.svc.ListUsers()
	if err != nil {
		return nil, err
	}
	out := make([]commonopsapi.User, len(raw))
	for i, u := range raw {
		out[i] = toDTOUser(u)
	}
	return out, nil
}

// CreateUser 创建用户并返回 Ops 传输对象。
func (a authServiceAdapter) CreateUser(name string, roles []string) (commonopsapi.User, error) {
	u, err := a.svc.CreateUser(name, roles)
	if err != nil {
		return commonopsapi.User{}, err
	}
	return toDTOUser(*u), nil
}

// IssueToken 为指定用户签发新访问令牌。
func (a authServiceAdapter) IssueToken(userID string) (string, pairToken, error) {
	plain, info, err := a.svc.IssueToken(userID)
	if err != nil {
		return "", pairToken{}, err
	}
	return plain, pairToken{ID: info.ID, CreatedAt: info.CreatedAt, Revoked: info.Revoked}, nil
}

// ListTokens 查询指定用户的全部访问令牌元数据。
func (a authServiceAdapter) ListTokens(userID string) ([]pairToken, error) {
	raw, err := a.svc.ListTokens(userID)
	if err != nil {
		return nil, err
	}
	out := make([]pairToken, len(raw))
	for i, tok := range raw {
		out[i] = pairToken{ID: tok.ID, CreatedAt: tok.CreatedAt, Revoked: tok.Revoked}
	}
	return out, nil
}

// RevokeToken 吊销指定 ID 的访问令牌。
func (a authServiceAdapter) RevokeToken(id string) error { return a.svc.RevokeToken(id) }

// isActiveAdmin 报告用户是否处于活跃状态且具有 admin 角色。
func isActiveAdmin(u commonopsapi.User) bool {
	return u.Status == "active" && slices.Contains(u.Roles, "admin")
}

// resolveActiveAdmin 按 ID 或用户名查找唯一的活跃管理员账号。
func resolveActiveAdmin(users []commonopsapi.User, target string) (commonopsapi.User, error) {
	var matched bool
	var active []commonopsapi.User
	for _, u := range users {
		if u.ID == target {
			if !isActiveAdmin(u) {
				return commonopsapi.User{}, &pairError{http.StatusConflict, "目标用户不是活跃管理员"}
			}
			return u, nil
		}
		if u.Name == target {
			matched = true
			if isActiveAdmin(u) {
				active = append(active, u)
			}
		}
	}
	switch {
	case len(active) == 1:
		return active[0], nil
	case len(active) > 1:
		return commonopsapi.User{}, &pairError{http.StatusConflict, "存在多个同名活跃管理员，请使用用户 ID 指定 --recover"}
	case matched:
		return commonopsapi.User{}, &pairError{http.StatusConflict, "目标用户不是活跃管理员"}
	default:
		return commonopsapi.User{}, &pairError{http.StatusNotFound, "未找到指定的管理员"}
	}
}
