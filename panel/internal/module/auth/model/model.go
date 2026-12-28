// Package model 是 auth 模块的 GORM 结构体：后台管理员名单。
package model

import (
	"time"

	"github.com/google/uuid"
)

// Admin 是 admins 表的一行：在表里（且账号 active）就是管理员，后台不分角色。
type Admin struct {
	UserID    uuid.UUID  `gorm:"column:user_id;type:uuid;primaryKey"`
	GrantedBy *uuid.UUID `gorm:"column:granted_by;type:uuid"`
	CreatedAt time.Time  `gorm:"column:created_at;autoCreateTime"`
}

// TableName 固定表名。
func (Admin) TableName() string { return "admins" }

// APIToken 是 admin_api_tokens 表的一行：管理员给 AI 客户端（MCP）建的长期令牌，库里只存明文的 SHA-256。
type APIToken struct {
	ID         uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	UserID     uuid.UUID  `gorm:"column:user_id;type:uuid"`
	Name       string     `gorm:"column:name"`
	Scope      string     `gorm:"column:scope"`
	TokenHash  []byte     `gorm:"column:token_hash"`
	TokenTail  string     `gorm:"column:token_tail"`
	Epoch      string     `gorm:"column:epoch"`
	CreatedAt  time.Time  `gorm:"column:created_at"`
	ExpiresAt  time.Time  `gorm:"column:expires_at"`
	LastUsedAt *time.Time `gorm:"column:last_used_at"`
	RevokedAt  *time.Time `gorm:"column:revoked_at"`
}

// TableName 固定表名。
func (APIToken) TableName() string { return "admin_api_tokens" }
