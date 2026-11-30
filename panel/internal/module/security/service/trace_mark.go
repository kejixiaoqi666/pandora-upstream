package service

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 水印溯源：管理员粘贴一段被转贴的订阅内容，按里面的标记查回是哪份凭据、哪个账号。
// 标记由订阅模块按凭据算（见订阅模块 watermark.go），防御中心只开关与查人。

// ActionTraceMark 是溯源水印的审计动作：查人属于敏感读，留痕。
const ActionTraceMark = "guard.trace_mark"

const traceMarkMaxText = 2 << 20

// MarkRef 是订阅模块查回的一个标记归属。
type MarkRef struct {
	Mark         string
	UserID       uuid.UUID
	CredentialID uuid.UUID
	Revoked      bool
}

// MarkTracer 从一段文本里找标记并查回凭据归属；订阅 service 经适配器满足。可选端口：没接时溯源回 503。
type MarkTracer interface {
	MarkOwners(ctx context.Context, text string) ([]MarkRef, error)
}

// UseMarkTracer 只在启动装配时调用（不并发安全）。
func (s *Service) UseMarkTracer(t MarkTracer) { s.marks = t }

// WatermarkOn 报告订阅水印开关（订阅模块拉取时读，读进程内快照，不查库）。
func (s *Service) WatermarkOn() bool { return s.snap.Load().watermark }

// RequireIPv4 报告是否要求用户门户只接受 IPv4 来源（设置 site_require_ipv4，热路径只读快照）。
func (s *Service) RequireIPv4() bool { return s.snap.Load().requireIPv4 }

// RejectIPv6 记一次 IPv6 来源被拒（网站范围、已拦、原因 ipv6_rejected），防御总览的原因分布和命中趋势里能看到被拒次数，
// 用来判断这条规则挡掉了多少人。已登录用户的每个请求都会被拒，所以只有 event 为真（登录、注册这类尝试）才另记一条事件；
// 计数不进「每小时命中数告警」，免得一条常开的规则把告警刷出来。
func (s *Service) RejectIPv6(ctx context.Context, ip, userAgent string, event bool) {
	hour := s.clock().Truncate(time.Hour).Unix()
	s.mu.Lock()
	s.counters[counterKey{hour, ScopeSite, VerdictBlocked, ReasonIPv6Rejected}]++
	s.mu.Unlock()
	if !event {
		return
	}
	if len(userAgent) > maxUALen {
		userAgent = userAgent[:maxUALen]
	}
	s.enqueueEvent(model.Event{At: s.clock(), RequestID: requestIDPtr(reqmeta.From(ctx).RequestID), Scope: ScopeSite, Verdict: VerdictBlocked, Reason: ReasonIPv6Rejected, IP: ip, UserAgent: userAgent})
}

// MarkHit 是一个标记的溯源结果。
type MarkHit struct {
	Mark         string
	UserID       uuid.UUID
	Email        string
	CredentialID uuid.UUID
	Revoked      bool
}

// TraceMark 找出文本里所有水印标记并查回账号。文本里没有标记返回空列表；写审计（只记命中的账号，不记文本）。
func (s *Service) TraceMark(ctx context.Context, text string) ([]MarkHit, error) {
	if strings.TrimSpace(text) == "" || len(text) > traceMarkMaxText {
		return nil, errs.Invalid(map[string]string{"text": "粘贴订阅内容，不超过 2 MiB"})
	}
	if s.marks == nil {
		return nil, errs.New(errs.Unavailable)
	}
	refs, err := s.marks.MarkOwners(ctx, text)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(refs))
	for _, r := range refs {
		ids = append(ids, r.UserID)
	}
	emails := s.emailsOf(ctx, ids)
	out := make([]MarkHit, 0, len(refs))
	users := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, MarkHit{Mark: r.Mark, UserID: r.UserID, Email: emails[r.UserID], CredentialID: r.CredentialID, Revoked: r.Revoked})
		users = append(users, r.UserID.String())
	}
	if len(out) > 0 {
		if err := s.audit.Write(ctx, auditsvc.Event{Action: ActionTraceMark, ResourceType: "guard_trace", Data: map[string]any{"users": users}}); err != nil {
			return nil, err
		}
	}
	return out, nil
}
