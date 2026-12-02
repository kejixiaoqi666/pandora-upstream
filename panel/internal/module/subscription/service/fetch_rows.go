package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/repo"
)

// 本文件把拉取日志交给防御中心：逐行（配置模拟、行为规则）与按天汇总（长期留存）。
// 明文 IP、UA 在这里解封；防御中心按明文处理，不碰密文。

// FetchRowView 是一条拉取日志的明文视图。
type FetchRowView struct {
	At        time.Time
	RequestID *string
	IP        string
	UserAgent string
	Family    string
	Result    string
	UserID    *uuid.UUID
	// 只有 FetchRows 填：这行属于哪份订阅、是不是分销订阅
	SubscriptionID *uuid.UUID
	Reseller       bool
}

// FetchRows 取 since 之后最近的 limit 行，时间从旧到新。
func (s *Service) FetchRows(ctx context.Context, since time.Time, limit int) ([]FetchRowView, error) {
	rows, err := s.repo.FetchRows(ctx, since, limit)
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]FetchRowView, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		out = append(out, FetchRowView{
			At: r.At, RequestID: r.RequestID, IP: s.openFetchLogField(r.IPEnc), UserAgent: s.openFetchLogField(r.UAEnc),
			Family: r.UAFamily, Result: r.Result, UserID: r.UserID,
			SubscriptionID: r.SubscriptionID, Reseller: r.Reseller,
		})
	}
	return out, nil
}

// RequestFetch 是按完整请求编号读到的拉取事实；不解封原文，只交付日志记录的家族与结果。
type RequestFetch struct {
	ID                                   uuid.UUID
	At                                   time.Time
	UserID, SubscriptionID, CredentialID *uuid.UUID
	UAFamily, Result                     string
	Format                               *string
	Ops                                  bool
}

func (s *Service) FetchByRequestID(ctx context.Context, id string, limit int) ([]RequestFetch, error) {
	rows, err := s.repo.FetchByRequestID(ctx, id, limit)
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]RequestFetch, 0, len(rows))
	for _, row := range rows {
		out = append(out, RequestFetch(row))
	}
	return out, nil
}

// FetchDailyView 是一个用户一天的拉取汇总。
type FetchDailyView struct {
	UserID   uuid.UUID
	Day      time.Time
	Pulls    int
	Failures int
	IPs      int
}

// FetchDaily 汇总 [from, to) 内每个用户每天（北京时间）的拉取。
func (s *Service) FetchDaily(ctx context.Context, from, to time.Time) ([]FetchDailyView, error) {
	rows, err := s.repo.FetchDaily(ctx, from, to)
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]FetchDailyView, 0, len(rows))
	for _, r := range rows {
		out = append(out, FetchDailyView{UserID: r.UserID, Day: r.Day, Pulls: r.Pulls, Failures: r.Failures, IPs: r.IPs})
	}
	return out, nil
}

// AccountFactView 是一个用户的订阅事实。
type AccountFactView struct {
	UserID    uuid.UUID
	Created   time.Time
	Active    bool
	UsedBytes int64
}

// AccountFacts 读每个有订阅的用户：最早开通时间、是否有生效订阅、usedSince 以来用了多少流量。
func (s *Service) AccountFacts(ctx context.Context, usedSince time.Time) ([]AccountFactView, error) {
	rows, err := s.repo.AccountFacts(ctx, usedSince)
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]AccountFactView, 0, len(rows))
	for _, r := range rows {
		out = append(out, AccountFactView{UserID: r.UserID, Created: r.Created, Active: r.Active, UsedBytes: r.Used})
	}
	return out, nil
}

// ResellerSubFactView 是一份分销订阅的事实。
type ResellerSubFactView struct {
	SubscriptionID uuid.UUID
	UserID         uuid.UUID // 属主，即分销商账号
	Created        time.Time
	Active         bool
	UsedBytes      int64
}

// ResellerSubFacts 读每份分销订阅：属主、开通时间、是否生效、usedSince 以来用了多少流量。
func (s *Service) ResellerSubFacts(ctx context.Context, usedSince time.Time) ([]ResellerSubFactView, error) {
	rows, err := s.repo.ResellerSubFacts(ctx, usedSince)
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]ResellerSubFactView, 0, len(rows))
	for _, r := range rows {
		out = append(out, ResellerSubFactView{SubscriptionID: r.SubscriptionID, UserID: r.UserID, Created: r.Created, Active: r.Active, UsedBytes: r.Used})
	}
	return out, nil
}

func (s *Service) fetchViews(rows []repo.FetchRowRec) []FetchRowView {
	out := make([]FetchRowView, 0, len(rows))
	for _, r := range rows {
		out = append(out, FetchRowView{At: r.At, RequestID: r.RequestID, IP: s.openFetchLogField(r.IPEnc), UserAgent: s.openFetchLogField(r.UAEnc), Family: r.UAFamily, Result: r.Result, UserID: r.UserID})
	}
	return out
}

// FetchByIP 取某个来源 IP since 之后最近的 limit 行，时间从新到旧。
func (s *Service) FetchByIP(ctx context.Context, ip string, since time.Time, limit int) ([]FetchRowView, error) {
	hashes, err := s.traceExtraIPHashes([]string{ip})
	if err != nil || len(hashes) == 0 {
		return nil, err
	}
	rows, err := s.repo.FetchRowsByIPHash(ctx, hashes[0], since, limit)
	if err != nil {
		return nil, subErr(err)
	}
	return s.fetchViews(rows), nil
}

// FetchByUser 取某个用户 since 之后最近的 limit 行，时间从新到旧。
func (s *Service) FetchByUser(ctx context.Context, userID uuid.UUID, since time.Time, limit int) ([]FetchRowView, error) {
	rows, err := s.repo.FetchRowsByUser(ctx, userID, since, limit)
	if err != nil {
		return nil, subErr(err)
	}
	return s.fetchViews(rows), nil
}
