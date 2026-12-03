package service

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// 本文件是账号行为判定、配置模拟、案件用到的外部端口。数据来自别的模块，经 app 的适配器接进来。

// FetchRow 是一条订阅拉取日志的明文视图（没认证成功的失败行 UserID 为 nil）。
type FetchRow struct {
	At        time.Time
	RequestID *string
	IP        string
	UserAgent string
	Family    string
	Result    string
	UserID    *uuid.UUID
	// 只有 FetchRows 填：这行属于哪份订阅、是不是分销订阅（分销订阅按订阅单独算，不并进属主账号）
	SubscriptionID *uuid.UUID
	Reseller       bool
}

// DailyRow 是一个用户一天（北京时间）的拉取汇总。
type DailyRow struct {
	UserID   uuid.UUID
	Day      time.Time
	Pulls    int
	Failures int
	IPs      int
}

// AccountFact 是规则要用的账号事实：订阅何时开通、现在是否有生效的订阅、近期用了多少流量。
type AccountFact struct {
	UserID    uuid.UUID
	Created   time.Time
	Active    bool
	UsedBytes int64
}

// ResellerSubFact 是一份分销订阅的事实，口径同 AccountFact，只是单位是订阅；OwnerID 是分销商账号。
type ResellerSubFact struct {
	SubscriptionID uuid.UUID
	OwnerID        uuid.UUID
	Created        time.Time
	Active         bool
	UsedBytes      int64
}

// BehaviorSource 提供拉取日志逐行、每日汇总和账号事实；subscription 经 app 的适配器满足。
type BehaviorSource interface {
	ProfileSource
	FetchByRequestID(ctx context.Context, id string, limit int) ([]RequestFetch, error)
	FetchRows(ctx context.Context, since time.Time, limit int) ([]FetchRow, error)
	FetchDaily(ctx context.Context, from, to time.Time) ([]DailyRow, error)
	AccountFacts(ctx context.Context, usedSince time.Time) ([]AccountFact, error)
	ResellerSubFacts(ctx context.Context, usedSince time.Time) ([]ResellerSubFact, error)
}

// UserDirectory 按 id 批量取邮箱；identity 满足。
type UserDirectory interface {
	Emails(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	IDsByEmail(ctx context.Context, q string, limit int) ([]uuid.UUID, error)
}

// AccountActions 是案件里能直接做的账号处置：停用与恢复。identity 的 SetStatus 经适配器满足，
// 它自己写审计、吊销会话、拦「改自己」和「最后一个管理员」。
type AccountActions interface {
	Suspend(ctx context.Context, userID uuid.UUID, reason string) error
	Restore(ctx context.Context, userID uuid.UUID) error
}

// UseBehavior 接上行为判定要用的三个端口。
func (s *Service) UseBehavior(src BehaviorSource, dir UserDirectory, act AccountActions) {
	s.behavior, s.dir, s.actions = src, dir, act
}

// ProfileSource 是溯源抽屉要用的两条窄读：某个来源 IP 的拉取、某个账号的拉取（时间从新到旧）。
type ProfileSource interface {
	FetchByIP(ctx context.Context, ip string, since time.Time, limit int) ([]FetchRow, error)
	FetchByUser(ctx context.Context, userID uuid.UUID, since time.Time, limit int) ([]FetchRow, error)
}
