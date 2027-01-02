// Package control provides the offline server control-plane service used by
// the thin hbots CLI layer (user/token management, secret management,
// workspace config discovery, and server status/config inspection).
package control

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/secret"
)

// DefaultWorkspace is the fallback workspace directory searched when no config path is provided.
const DefaultWorkspace = "./.botgate"

// User is the control-plane representation of an identity user.
type User struct {
	ID     string
	Name   string
	Status string
	Roles  []string
}

// TokenInfo is the non-secret metadata for an issued user token.
type TokenInfo struct {
	ID        string
	UserID    string
	CreatedAt time.Time
	Revoked   bool
}

// IssuedToken carries a newly issued plaintext token alongside its metadata.
type IssuedToken struct {
	Plain string
	Info  TokenInfo
}

// PairAdminResult is returned by PairAdmin.
type PairAdminResult struct {
	User  User
	Token IssuedToken
}

// ServerStatus describes whether the configured HTTP listener is reachable.
type ServerStatus struct {
	State        string
	Addr         string
	Workspace    string
	PipelinesDir string
}

// ServerConfigSummary holds non-sensitive resolved server configuration fields.
type ServerConfigSummary struct {
	Workspace       string
	Addr            string
	OpsAddr         string
	PipelinesDir    string
	AuthDBPath      string
	SecretDBPath    string
	SecretNamespace string
}

// ResolveConfigPath returns the explicit path when provided, or probes
// ./config.yaml and ./.botgate/config.yaml in the current working directory.
func ResolveConfigPath(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		return path, nil
	}
	for _, candidate := range []string{"config.yaml", filepath.Join(DefaultWorkspace, "config.yaml")} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("未找到配置文件：请使用 -c 指定，或创建 config.yaml")
}

// LoadConfig resolves the workspace config path and loads the assembly configuration.
func LoadConfig(explicit string) (config.Config, error) {
	cfgPath, err := ResolveConfigPath(explicit)
	if err != nil {
		return config.Config{}, err
	}
	return config.LoadFile(cfgPath)
}

// DialAddr normalizes wildcard listen addresses (":port", "0.0.0.0:port", "[::]:port")
// into a loopback address suitable for TCP liveness checks.
func DialAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// Service implements offline server control-plane operations against a loaded app.Config.
type Service struct {
	cfg config.Config
}

// New constructs a Service from an already-loaded config.Config.
func New(cfg config.Config) *Service {
	return &Service{cfg: cfg}
}

// Open resolves and loads the workspace config, then returns a Service bound to it.
func Open(configPath string) (*Service, error) {
	cfg, err := LoadConfig(configPath)
	if err != nil {
		return nil, err
	}
	return New(cfg), nil
}

// Config returns a copy of the loaded assembly configuration.
func (s *Service) Config() config.Config {
	return s.cfg
}

// Status probes the configured HTTP listen address over TCP.
func (s *Service) Status() ServerStatus {
	state := "stopped"
	if conn, err := net.DialTimeout("tcp", DialAddr(s.cfg.Server.HTTP.Addr), 300*time.Millisecond); err == nil {
		state = "running"
		_ = conn.Close()
	}
	return ServerStatus{
		State:        state,
		Addr:         s.cfg.Server.HTTP.Addr,
		Workspace:    s.cfg.Workspace,
		PipelinesDir: s.cfg.Kernel.PipelinesDir,
	}
}

// ConfigSummary returns the non-sensitive subset of the resolved server config.
func (s *Service) ConfigSummary() ServerConfigSummary {
	return ServerConfigSummary{
		Workspace:       s.cfg.Workspace,
		Addr:            s.cfg.Server.HTTP.Addr,
		OpsAddr:         s.cfg.Server.HTTP.OpsAddr,
		PipelinesDir:    s.cfg.Kernel.PipelinesDir,
		AuthDBPath:      s.cfg.Auth.DBPath,
		SecretDBPath:    s.cfg.Secret.DBPath,
		SecretNamespace: s.cfg.Secret.Namespace,
	}
}

// PairAdmin initializes the first admin user (defaulting empty name to "admin")
// and issues an initial access token.
func (s *Service) PairAdmin(name string) (PairAdminResult, error) {
	if strings.TrimSpace(name) == "" {
		name = "admin"
	}
	svc, err := s.openAuth()
	if err != nil {
		return PairAdminResult{}, err
	}
	defer func() { _ = svc.Close() }()

	user, err := svc.InitFirstAdmin(name)
	if err != nil {
		return PairAdminResult{}, err
	}
	plain, info, err := svc.IssueToken(user.ID)
	if err != nil {
		return PairAdminResult{}, err
	}
	return PairAdminResult{
		User: User{ID: user.ID, Name: user.Name, Status: user.Status, Roles: append([]string(nil), user.Roles...)},
		Token: IssuedToken{
			Plain: plain,
			Info:  TokenInfo{ID: info.ID, UserID: info.UserID, CreatedAt: info.CreatedAt, Revoked: info.Revoked},
		},
	}, nil
}

// CreateUser creates a new user with the given name and roles.
func (s *Service) CreateUser(name string, roles []string) (User, error) {
	svc, err := s.openAuth()
	if err != nil {
		return User{}, err
	}
	defer func() { _ = svc.Close() }()

	user, err := svc.CreateUser(name, roles)
	if err != nil {
		return User{}, err
	}
	return User{ID: user.ID, Name: user.Name, Status: user.Status, Roles: append([]string(nil), user.Roles...)}, nil
}

// ListUsers returns all registered users.
func (s *Service) ListUsers() ([]User, error) {
	svc, err := s.openAuth()
	if err != nil {
		return nil, err
	}
	defer func() { _ = svc.Close() }()

	users, err := svc.ListUsers()
	if err != nil {
		return nil, err
	}
	out := make([]User, 0, len(users))
	for _, user := range users {
		out = append(out, User{ID: user.ID, Name: user.Name, Status: user.Status, Roles: append([]string(nil), user.Roles...)})
	}
	return out, nil
}

// IssueToken issues a new plaintext token for the given user ID.
func (s *Service) IssueToken(userID string) (IssuedToken, error) {
	svc, err := s.openAuth()
	if err != nil {
		return IssuedToken{}, err
	}
	defer func() { _ = svc.Close() }()

	plain, info, err := svc.IssueToken(userID)
	if err != nil {
		return IssuedToken{}, err
	}
	return IssuedToken{
		Plain: plain,
		Info:  TokenInfo{ID: info.ID, UserID: info.UserID, CreatedAt: info.CreatedAt, Revoked: info.Revoked},
	}, nil
}

// RevokeToken revokes the token with the given ID.
func (s *Service) RevokeToken(tokenID string) error {
	svc, err := s.openAuth()
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }()

	return svc.RevokeToken(tokenID)
}

// ListTokens lists non-secret token metadata across all users, or filtered to userID when non-empty.
func (s *Service) ListTokens(userID string) ([]TokenInfo, error) {
	svc, err := s.openAuth()
	if err != nil {
		return nil, err
	}
	defer func() { _ = svc.Close() }()

	users, err := svc.ListUsers()
	if err != nil {
		return nil, err
	}
	var out []TokenInfo
	for _, user := range users {
		if userID != "" && user.ID != userID {
			continue
		}
		items, err := svc.ListTokens(user.ID)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			out = append(out, TokenInfo{
				ID:        item.ID,
				UserID:    item.UserID,
				CreatedAt: item.CreatedAt,
				Revoked:   item.Revoked,
			})
		}
	}
	return out, nil
}

// SetSecret writes or updates a secret value by name.
func (s *Service) SetSecret(name, value string) error {
	svc, err := s.openSecrets()
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }()

	return svc.Set(name, value)
}

// ListSecrets returns all configured secret names.
func (s *Service) ListSecrets() ([]string, error) {
	svc, err := s.openSecrets()
	if err != nil {
		return nil, err
	}
	defer func() { _ = svc.Close() }()

	return svc.ListNames(), nil
}

// DeleteSecret removes the secret with the given name.
func (s *Service) DeleteSecret(name string) error {
	svc, err := s.openSecrets()
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }()

	return svc.Delete(name)
}

func (s *Service) openAuth() (*auth.Service, error) {
	return auth.NewService(auth.Config{DBPath: s.cfg.Auth.DBPath, SignKey: s.cfg.Auth.SignKey})
}

func (s *Service) openSecrets() (*secret.Service, error) {
	return secret.NewService(secret.Config{
		DBPath:     s.cfg.Secret.DBPath,
		MasterKey:  s.cfg.Secret.MasterKey,
		PrivateKey: s.cfg.Secret.PrivateKey,
	})
}
