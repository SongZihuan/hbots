package service

import "time"

// User 表示身份服务中的人类或 Bot 用户记录。
type User struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	Roles     []string  `json:"roles"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TokenInfo 表示不含明文与哈希的静态令牌元数据。
type TokenInfo struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

// storedToken 表示数据库中保存的带哈希静态令牌记录。
type storedToken struct {
	TokenInfo
	Hash string `json:"hash"`
}

// diskState 表示从 SQLite 加载的用户与静态令牌全量状态快照。
type diskState struct {
	Users  []User        `json:"users"`
	Tokens []storedToken `json:"tokens"`
}
