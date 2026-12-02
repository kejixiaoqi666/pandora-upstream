package service

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

// 内鬼组（security 模块持有名单，迁移 00166）：组内账号拉订阅与私有 DoH 时，线路在 deliverableNodes 这一个咽喉被换成
// 按真线路克隆的假线路（render.FakeNodes），代理 UUID 也换成假的；名字、数量、端口、userinfo、配置名、拉取日志都走原路，
// 用户页面一切不变。买、续、用照常，只是不再下发任何真线路。

// InsiderGroup 由 security 模块实现：账号是否在内鬼组里（进程内快照，不查库）。
type InsiderGroup interface {
	IsInsiderAccount(userID uuid.UUID) bool
}

// UseInsiderGroup 只在启动装配时调用（不并发安全）。
func (s *Service) UseInsiderGroup(g InsiderGroup) { s.insiders = g }

// insiderSeed 是假线路的种子：按账号固定，同账号的多份订阅、多个客户端看到的假线路一致。
func insiderSeed(userID uuid.UUID) string { return "insider/" + userID.String() }

// isInsider 回答账号是否在内鬼组里；没注入端口按不在。
func (s *Service) isInsider(userID uuid.UUID) bool {
	return s.insiders != nil && s.insiders.IsInsiderAccount(userID)
}

// fakeProxyUUID 是内鬼组账号写进订阅的假代理 UUID。
func fakeProxyUUID(userID uuid.UUID) uuid.UUID {
	return uuid.MustParse(render.FakeProxyUUID(insiderSeed(userID)))
}

// RotateNodeIdentities 换掉账号名下全部订阅（含分销）的节点身份，在事务里调用（入内鬼组时）：
// 他手里缓存的旧真配置在节点名单更新后立即连不上。订阅令牌不动，旧订阅链接继续有效（拉到的是假线路），
// 所以不走 rotateLocked，也不写用户可见的换链接记录；审计由调用方写。返回换了几份订阅。
func (s *Service) RotateNodeIdentities(ctx context.Context, userID uuid.UUID) (int, error) {
	ids, err := s.repo.AllSubscriptionIDsByUser(ctx, userID)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if _, err := s.repo.RotateProxyUUID(ctx, id); err != nil {
			return 0, err
		}
	}
	s.notifyRoster(ctx, ids...)
	return len(ids), nil
}
