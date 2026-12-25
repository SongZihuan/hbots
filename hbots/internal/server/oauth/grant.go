package oauth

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

const DefaultGrantTTL = 10 * time.Minute

type grantError struct {
	status int
	msg    string
}

func (e *grantError) Error() string { return e.msg }

var (
	ErrGrantNotReady     = &grantError{http.StatusServiceUnavailable, "服务端尚未就绪，请稍后重试"}
	ErrGrantInvalidCode  = &grantError{http.StatusUnauthorized, "一次性授权码无效或已过期"}
	ErrGrantUserRequired = &grantError{http.StatusBadRequest, "必须指定目标用户"}
)

type GrantIssueRequest struct {
	User string `json:"user"`
}
type GrantIssueResponse struct {
	Code      string    `json:"code"`
	UserID    string    `json:"user_id"`
	Username  string    `json:"username"`
	ExpiresAt time.Time `json:"expires_at"`
}
type Grant struct{ UserID, Username string }
type grantEntry struct {
	hash             [sha256.Size]byte
	expiresAt        time.Time
	userID, username string
}

// GrantManager stores one-time OAuth authorization code digests strictly in memory.
type GrantManager struct {
	mu      sync.Mutex
	auth    *auth.Service
	entries []grantEntry
	ttl     time.Duration
	now     func() time.Time
}

func NewGrantManager() *GrantManager {
	return &GrantManager{ttl: DefaultGrantTTL, now: func() time.Time { return time.Now().UTC() }}
}
func (g *GrantManager) BindAuth(svc *auth.Service) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.auth = svc
	if svc == nil {
		g.entries = nil
	}
}

func (g *GrantManager) Issue(user string) (GrantIssueResponse, error) {
	target := strings.TrimSpace(user)
	if target == "" {
		return GrantIssueResponse{}, ErrGrantUserRequired
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.auth == nil {
		return GrantIssueResponse{}, ErrGrantNotReady
	}
	users, err := g.auth.ListUsers()
	if err != nil {
		return GrantIssueResponse{}, err
	}
	idx, nameHits := -1, 0
	for i, u := range users {
		if u.ID == target {
			idx, nameHits = i, 1
			break
		}
		if u.Name == target {
			idx, nameHits = i, nameHits+1
		}
	}
	if idx < 0 {
		return GrantIssueResponse{}, &grantError{http.StatusNotFound, "未找到指定用户"}
	}
	if nameHits > 1 {
		return GrantIssueResponse{}, &grantError{http.StatusConflict, "存在多个同名用户，请使用用户 ID 指定"}
	}
	u := users[idx]
	if u.Status != "active" {
		return GrantIssueResponse{}, &grantError{http.StatusConflict, "目标用户状态非活跃，无法签发授权码"}
	}
	if slices.Contains(u.Roles, "admin") {
		return GrantIssueResponse{}, &grantError{http.StatusForbidden, "不允许为管理员签发 OAuth 授权码"}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return GrantIssueResponse{}, err
	}
	now := g.now()
	res := GrantIssueResponse{Code: hex.EncodeToString(raw), UserID: u.ID, Username: u.Name, ExpiresAt: now.Add(g.ttl)}
	g.entries = slices.DeleteFunc(g.entries, func(e grantEntry) bool { return !now.Before(e.expiresAt) })
	if len(g.entries) >= 64 {
		g.entries = g.entries[1:]
	}
	g.entries = append(g.entries, grantEntry{hash: sha256.Sum256([]byte(res.Code)), expiresAt: res.ExpiresAt, userID: u.ID, username: u.Name})
	return res, nil
}

// Consume verifies and immediately removes a one-time authorization code.
func (g *GrantManager) Consume(code string) (Grant, error) {
	if code = strings.TrimSpace(code); code == "" {
		return Grant{}, ErrGrantInvalidCode
	}
	digest := sha256.Sum256([]byte(code))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.auth == nil {
		return Grant{}, ErrGrantNotReady
	}
	now := g.now()
	g.entries = slices.DeleteFunc(g.entries, func(e grantEntry) bool { return !now.Before(e.expiresAt) })
	matched, dummy := -1, [sha256.Size]byte{}
	if len(g.entries) == 0 {
		_ = subtle.ConstantTimeCompare(digest[:], dummy[:])
	}
	for i := range g.entries {
		if subtle.ConstantTimeCompare(g.entries[i].hash[:], digest[:]) == 1 {
			matched = i
		}
	}
	if matched < 0 {
		return Grant{}, ErrGrantInvalidCode
	}
	e := g.entries[matched]
	g.entries = slices.Delete(g.entries, matched, matched+1)
	users, err := g.auth.ListUsers()
	if err != nil {
		return Grant{}, err
	}
	for _, u := range users {
		if u.ID != e.userID {
			continue
		}
		if u.Status != "active" || slices.Contains(u.Roles, "admin") {
			return Grant{}, ErrGrantInvalidCode
		}
		return Grant{UserID: u.ID, Username: u.Name}, nil
	}
	return Grant{}, ErrGrantInvalidCode
}

func (g *GrantManager) HandleControlIssue(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req GrantIssueRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	res, err := g.Issue(req.User)
	if err == nil {
		writeJSONStatus(w, http.StatusOK, res)
		return
	}
	var ge *grantError
	if errors.As(err, &ge) {
		writeJSONStatus(w, ge.status, map[string]string{"error": ge.msg})
		return
	}
	writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
}
