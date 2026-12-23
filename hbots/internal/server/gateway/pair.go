package gateway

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
)

const DefaultPairTTL = 10 * time.Minute

type pairError struct {
	status int
	msg    string
}

func (e *pairError) Error() string { return e.msg }

var (
	ErrPairNotReady              = &pairError{http.StatusServiceUnavailable, "服务端尚未就绪，请稍后重试"}
	ErrPairAdminExists           = &pairError{http.StatusConflict, "当前已存在活跃管理员，默认配对已拒绝；请改用管理员侧的用户创建流程，或使用 --recover <admin> 进行凭据恢复"}
	ErrPairInvalidCode           = &pairError{http.StatusUnauthorized, "invalid or expired pairing code"}
	ErrPairRevokeRequiresRecover = &pairError{http.StatusBadRequest, "--revoke-old 只能配合 --recover 使用"}
)

type PairIssueRequest struct {
	Recover   string `json:"recover,omitempty"`
	RevokeOld bool   `json:"revoke_old,omitempty"`
}
type PairIssueResponse struct {
	Code      string    `json:"code"`
	Mode      string    `json:"mode"`
	ExpiresAt time.Time `json:"expires_at"`
	UserID    string    `json:"user_id,omitempty"`
	UserName  string    `json:"user_name,omitempty"`
	RevokeOld bool      `json:"revoke_old,omitempty"`
}
type PairRedeemRequest struct {
	Code string `json:"code"`
	Name string `json:"name,omitempty"`
}
type PairUser struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Status string   `json:"status"`
	Roles  []string `json:"roles"`
}
type PairRedeemResponse struct {
	User             PairUser  `json:"user"`
	Token            string    `json:"token"`
	TokenID          string    `json:"token_id"`
	CreatedAt        time.Time `json:"created_at"`
	RevokedOldTokens int       `json:"revoked_old_tokens,omitempty"`
}
type pairEntry struct {
	hash           [sha256.Size]byte
	expiresAt      time.Time
	recoverUserID  string
	revokeOld      bool
	revokedOld     int
	orphanTokenIDs []string
}

type pairToken struct {
	ID        string
	CreatedAt time.Time
	Revoked   bool
}

type pairAuth interface {
	ListUsers() ([]PairUser, error)
	CreateUser(name string, roles []string) (PairUser, error)
	IssueToken(userID string) (string, pairToken, error)
	ListTokens(userID string) ([]pairToken, error)
	RevokeToken(id string) error
}

// PairManager holds one-time pairing code digests strictly in memory.
type PairManager struct {
	mu                     sync.Mutex
	auth                   pairAuth
	entries                []pairEntry
	pendingBootstrapUserID string
	ttl                    time.Duration
	now                    func() time.Time
}

func NewPairManager() *PairManager {
	return &PairManager{ttl: DefaultPairTTL, now: func() time.Time { return time.Now().UTC() }}
}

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

func (p *PairManager) Issue(req PairIssueRequest) (PairIssueResponse, error) {
	target := strings.TrimSpace(req.Recover)
	if req.RevokeOld && target == "" {
		return PairIssueResponse{}, ErrPairRevokeRequiresRecover
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	users, err := p.listUsersLocked()
	if err != nil {
		return PairIssueResponse{}, err
	}
	res := PairIssueResponse{Mode: "bootstrap", RevokeOld: req.RevokeOld}
	if target == "" {
		if _, _, err := p.bootstrapTargetLocked(users); err != nil {
			return PairIssueResponse{}, err
		}
	} else if u, err := resolveActiveAdmin(users, target); err != nil {
		return PairIssueResponse{}, err
	} else {
		res.Mode, res.UserID, res.UserName = "recover", u.ID, u.Name
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return PairIssueResponse{}, err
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

func (p *PairManager) Redeem(req PairRedeemRequest) (PairRedeemResponse, error) {
	code := strings.TrimSpace(req.Code)
	if code == "" {
		return PairRedeemResponse{}, ErrPairInvalidCode
	}
	digest := sha256.Sum256([]byte(code))
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.auth == nil {
		return PairRedeemResponse{}, ErrPairNotReady
	}
	idx := p.lookupLocked(digest, p.now())
	if idx < 0 {
		return PairRedeemResponse{}, ErrPairInvalidCode
	}
	entry := &p.entries[idx]
	users, err := p.listUsersLocked()
	if err != nil {
		return PairRedeemResponse{}, err
	}
	target, err := p.resolveRedeemTargetLocked(users, entry.recoverUserID, req.Name)
	if err != nil {
		return PairRedeemResponse{}, err
	}
	var oldTokens []pairToken
	if entry.revokeOld {
		oldTokens, err = p.auth.ListTokens(target.ID)
		if err != nil {
			return PairRedeemResponse{}, err
		}
	}
	plain, info, err := p.auth.IssueToken(target.ID)
	if err != nil {
		return PairRedeemResponse{}, err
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
				return PairRedeemResponse{}, err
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
	return PairRedeemResponse{User: target, Token: plain, TokenID: info.ID, CreatedAt: info.CreatedAt, RevokedOldTokens: totalRevoked}, nil
}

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

func (p *PairManager) resolveRedeemTargetLocked(users []PairUser, recoverUserID, reqName string) (PairUser, error) {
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
		return PairUser{}, err
	}
	p.pendingBootstrapUserID = target.ID
	return target, nil
}

func (p *PairManager) bootstrapTargetLocked(users []PairUser) (PairUser, bool, error) {
	var only PairUser
	activeCount := 0
	for _, u := range users {
		if isActiveAdmin(u) {
			activeCount++
			only = u
		}
	}
	if activeCount == 0 {
		p.pendingBootstrapUserID = ""
		return PairUser{}, false, nil
	}
	if activeCount == 1 && p.pendingBootstrapUserID != "" && only.ID == p.pendingBootstrapUserID {
		tokens, err := p.auth.ListTokens(only.ID)
		if err != nil {
			return PairUser{}, false, err
		}
		if len(tokens) == 0 {
			return only, true, nil
		}
	}
	p.pendingBootstrapUserID = ""
	return PairUser{}, false, ErrPairAdminExists
}

func (p *PairManager) HandleControlIssue(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req PairIssueRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	res, err := p.Issue(req)
	writePairResponse(w, res, err, false)
}

func (p *PairManager) HandleOpsRedeem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req PairRedeemRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "pairing code is required"})
		return
	}
	res, err := p.Redeem(req)
	writePairResponse(w, res, err, true)
}

func writePairResponse(w http.ResponseWriter, res any, err error, hideInternal bool) {
	if err == nil {
		writeJSON(w, http.StatusOK, res)
		return
	}
	var pe *pairError
	if errors.As(err, &pe) {
		writeJSON(w, pe.status, map[string]string{"error": pe.msg})
		return
	}
	msg := err.Error()
	if hideInternal {
		msg = "pairing failed"
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": msg})
}

func (p *PairManager) listUsersLocked() ([]PairUser, error) {
	if p.auth == nil {
		return nil, ErrPairNotReady
	}
	return p.auth.ListUsers()
}

type authServiceAdapter struct{ svc *auth.Service }

func (a authServiceAdapter) ListUsers() ([]PairUser, error) {
	raw, err := a.svc.ListUsers()
	if err != nil {
		return nil, err
	}
	out := make([]PairUser, len(raw))
	for i, u := range raw {
		out[i] = PairUser{ID: u.ID, Name: u.Name, Status: u.Status, Roles: append([]string(nil), u.Roles...)}
	}
	return out, nil
}

func (a authServiceAdapter) CreateUser(name string, roles []string) (PairUser, error) {
	u, err := a.svc.CreateUser(name, roles)
	if err != nil {
		return PairUser{}, err
	}
	return PairUser{ID: u.ID, Name: u.Name, Status: u.Status, Roles: append([]string(nil), u.Roles...)}, nil
}

func (a authServiceAdapter) IssueToken(userID string) (string, pairToken, error) {
	plain, info, err := a.svc.IssueToken(userID)
	if err != nil {
		return "", pairToken{}, err
	}
	return plain, pairToken{ID: info.ID, CreatedAt: info.CreatedAt, Revoked: info.Revoked}, nil
}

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

func (a authServiceAdapter) RevokeToken(id string) error { return a.svc.RevokeToken(id) }

func isActiveAdmin(u PairUser) bool { return u.Status == "active" && slices.Contains(u.Roles, "admin") }

func resolveActiveAdmin(users []PairUser, target string) (PairUser, error) {
	var matched bool
	var active []PairUser
	for _, u := range users {
		if u.ID == target {
			if !isActiveAdmin(u) {
				return PairUser{}, &pairError{http.StatusConflict, "目标用户不是活跃管理员"}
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
		return PairUser{}, &pairError{http.StatusConflict, "存在多个同名活跃管理员，请使用用户 ID 指定 --recover"}
	case matched:
		return PairUser{}, &pairError{http.StatusConflict, "目标用户不是活跃管理员"}
	default:
		return PairUser{}, &pairError{http.StatusNotFound, "未找到指定的管理员"}
	}
}
