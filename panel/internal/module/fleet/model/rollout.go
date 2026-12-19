package model

import (
	"time"

	"github.com/google/uuid"
)

// Rollout 是 fleet_rollout 表的唯一一行（迁移 00242，ID 恒为 1）：节点端收敛的设置。
type Rollout struct {
	// Mode 是 off、observe 或 on
	Mode string `gorm:"column:mode"`
	// Follow：面板带来序号更高的节点包时自动把它定为目标；库里缺省 true
	Follow bool `gorm:"column:follow"`
	// 目标的四列同空同有
	TargetManifestSHA *string    `gorm:"column:target_manifest_sha"`
	TargetVersion     *string    `gorm:"column:target_version"`
	TargetSerial      *int64     `gorm:"column:target_serial"`
	TargetSince       *time.Time `gorm:"column:target_since"`
	// Pilots 是 uuid[] 列，由 repo 用 SQL 读写（读出转成文本再解析），不经 GORM 映射
	Pilots    []uuid.UUID `gorm:"-"`
	UpdatedAt time.Time   `gorm:"column:updated_at"`
}

// TableName 固定表名。
func (Rollout) TableName() string { return "fleet_rollout" }

// RolloutExcluded 是 fleet_rollout_excluded 表的一行：一台暂不升的服务器与原因。
type RolloutExcluded struct {
	ServerID  uuid.UUID `gorm:"column:server_id;type:uuid;primaryKey"`
	Reason    string    `gorm:"column:reason"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

// TableName 固定表名。
func (RolloutExcluded) TableName() string { return "fleet_rollout_excluded" }
