package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"go.uber.org/zap"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/module/notify/model"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

var _ identitysvc.VerificationMailer = (*Service)(nil)

// kickPayload 是提交后补派任务的固定载荷。asynq.Unique 按「队列 + 类型 + 载荷」算去重键，载荷必须固定，
// 所以不像 jobs.NewTask 那样带 req_id（派发一次处理很多条投递，本来也不属于某一个请求）。
var kickPayload = []byte(`{"data":{"kick":true}}`)

// deliveryPayload 是封存在 payload_enc 里的内容。
type deliveryPayload struct {
	To       string            `json:"to"`
	Vars     map[string]string `json:"vars"`
	TicketID string            `json:"ticket_id,omitempty"` // 管理员工单提醒带上工单 id，派发成功后记映射；其余投递为空
}

// deliveryAAD 是封存 payload 的附加数据，绑定到投递 id，防止密文被挪到别的行。
func deliveryAAD(id uuid.UUID) []byte {
	return []byte("notification_deliveries.payload:" + id.String())
}

// recipientHash 是收件地址的 HMAC（小写后计算）。
func (s *Service) recipientHash(address string) []byte {
	return s.keys.HMAC(crypto.InfoHMACNotify, []byte(strings.ToLower(address)))
}

// SendToAddress 实现 identity 的 VerificationMailer：在调用方事务里写一条 queued 投递，提交后入队派发。
// 模板缺失时只记日志不报错（业务不因模板被删而失败）；SMTP 未配置、notify.email 关闭都照写记录。
func (s *Service) SendToAddress(ctx context.Context, templateCode, address string, vars map[string]string, userID *uuid.UUID) error {
	address = strings.TrimSpace(address)
	if !identitysvc.ValidEmail(address) {
		// 不回字段错误：找回、注册的 start 对存在与不存在的账号必须同样响应，这里报错会成为判别口。
		// 地址格式由 identity 在注册时用同一个 ValidEmail 拒绝，走到这里只记日志、不发
		plog.From(ctx).Warn("notify: 收件地址格式不正确，不发送", zap.String("template", templateCode))
		return nil
	}
	def, ok := lookupDef(templateCode, ChannelEmail)
	if !ok {
		return errs.Wrap(errs.Internal, fmt.Errorf("notify: 未登记的邮件模板 %q", templateCode))
	}

	payloadVars := make(map[string]string)
	for _, k := range def.Allowed {
		if v, ok := vars[k]; ok && !strings.ContainsRune(v, '\x00') {
			payloadVars[k] = v
		}
	}
	if containsAllowed(def.Allowed, "site") && !payloadVarsHas(payloadVars, "site") {
		site, err := s.settings.Site(ctx)
		if err != nil {
			return err
		}
		payloadVars["site"] = site.Name
	}

	return s.tx.Do(ctx, func(ctx context.Context) error {
		_, ok, err := s.store.GetTemplate(ctx, templateCode, ChannelEmail)
		if err != nil {
			return err
		}
		if !ok {
			plog.From(ctx).Warn("notify: 模板缺失，不发送", zap.String("template", templateCode))
			return nil
		}

		id, err := uuid.NewV7()
		if err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		raw, err := json.Marshal(deliveryPayload{To: address, Vars: payloadVars})
		if err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		blob, err := s.sealer.Seal(raw, deliveryAAD(id))
		if err != nil {
			return errs.Wrap(errs.Internal, err)
		}

		if err := s.store.InsertDelivery(ctx, &model.Delivery{
			ID:            id,
			UserID:        userID,
			TemplateCode:  templateCode,
			Channel:       ChannelEmail,
			RecipientHash: s.recipientHash(address),
			PayloadEnc:    blob,
			Status:        model.StatusQueued,
			MaxAttempts:   maxAttempts,
		}); err != nil {
			return err
		}

		tx.AfterCommit(ctx, TaskDispatch, s.kick)
		return nil
	})
}

func containsAllowed(allowed []string, name string) bool {
	for _, k := range allowed {
		if k == name {
			return true
		}
	}
	return false
}

func payloadVarsHas(m map[string]string, key string) bool {
	_, ok := m[key]
	return ok
}

// kick 入队一次 notify:dispatch；失败只记日志，周期任务会补发。
// 用 asynq.Unique 去重（同一时刻至多一个排队或在跑的补派，加上周期派发），不用固定 TaskID：
// 任务超时（asynq 的任务期限 DispatchTimeout）失败后进归档，归档的任务永久占着它的 TaskID，之后每次 kick 都冲突被悄悄丢掉
// （线上 11-04 起整整六天没有一次补派生效，邮件靠周期任务晚 15 到 60 秒才发）。去重锁只占 DispatchTimeout，到期自动放开。
func (s *Service) kick(ctx context.Context) {
	if s.queue == nil {
		return
	}
	_, err := s.queue.EnqueueContext(ctx, asynq.NewTask(TaskDispatch, kickPayload),
		asynq.Queue("default"),
		asynq.MaxRetry(0),
		asynq.Timeout(DispatchTimeout),
		asynq.Unique(DispatchTimeout),
	)
	if err != nil {
		if errors.Is(err, asynq.ErrDuplicateTask) {
			return
		}
		plog.From(ctx).Warn("notify: 入队投递任务失败，等周期任务补发", zap.Error(err))
	}
}
