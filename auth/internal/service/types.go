package service

import "time"

type User struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	Roles     []string  `json:"roles"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type TokenInfo struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

type storedToken struct {
	TokenInfo
	Hash string `json:"hash"`
}

type diskState struct {
	Users  []User        `json:"users"`
	Tokens []storedToken `json:"tokens"`
}
