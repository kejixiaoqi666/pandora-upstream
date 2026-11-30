package service

// 站点级 DoH 密钥（用户 2026-11-11 定「绑定机场而不是和用户扯关系」「借出去」）：
//   - 密钥不属于任何用户、订阅、套餐，只能查伪装域名表（全表，A 与 AAAA），拿不到订阅内容、节点名单；
//   - 链接形状与订阅 DoH 相同（<前缀>/<密钥>/dns-query），密钥以 pdk- 开头，据此分流到这里，订阅令牌通道不受影响；
//   - 只存 sha256，明文只在创建时返回一次；后台可建多把带标签的密钥（自用、借给别的机场），各自限额、可吊销；
//   - 失败（不存在、已吊销、前缀不对）一律 ErrPullDenied，由 handler 回伪装 404。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

const (
	// dohKeyTokenPrefix 是密钥令牌的固定前缀；订阅令牌不带它，据此分流。
	dohKeyTokenPrefix = "pdk-"
	// DefaultDoHKeyLimitPerHour 是新密钥每小时查询上限的缺省值。
	DefaultDoHKeyLimitPerHour = 20000
	// DoHKeyLimitMax 是单把密钥每小时上限的最大值。
	DoHKeyLimitMax = 1000000
	// DoHKeyLabelMax、DoHKeyNoteMax 是标签与备注的最大字符数（按 rune）。
	DoHKeyLabelMax = 40
	DoHKeyNoteMax  = 200
	// dohKeyTouchGap 是最近使用时间的写入间隔下限。
	dohKeyTouchGap = 5 * time.Minute

	// 审计动作与资源类型。
	ActionDoHKeyCreated        = "subscription.doh_key_created"
	ActionDoHKeyUpdated        = "subscription.doh_key_updated"
	ActionDoHKeyRevoked        = "subscription.doh_key_revoked"
	ResourceSubscriptionDoHKey = "subscription_doh_key"
)

// DoHKey 是后台列表里的一把密钥（不含明文）。
type DoHKey struct {
	ID           uuid.UUID
	Label        string
	Hint         string
	LimitPerHour int
	Active       bool
	Note         string
	CreatedAt    time.Time
	RevokedAt    *time.Time
	LastUsedAt   *time.Time
}

// DoHKeyCreated 是新建结果：明文令牌与拼好的链接只此一次。
type DoHKeyCreated struct {
	Key     DoHKey
	Token   string
	URL     string   // 主链接；没配 DoH 对外地址时为空
	Backups []string // 备用链接
}

func dohKeyFrom(r repo.DoHKeyRow) DoHKey {
	return DoHKey{
		ID: r.ID, Label: r.Label, Hint: r.KeyHint, LimitPerHour: r.LimitPerHour, Active: r.Status == "active",
		Note: r.Note, CreatedAt: r.CreatedAt, RevokedAt: r.RevokedAt, LastUsedAt: r.LastUsedAt,
	}
}

func invalidKey(field, msg string) error { return errs.Invalid(map[string]string{field: msg}) }

func normalizeDoHKeyInput(label, note string, limit int) (string, string, int, error) {
	label, note = strings.TrimSpace(label), strings.TrimSpace(note)
	if label == "" || utf8.RuneCountInString(label) > DoHKeyLabelMax {
		return "", "", 0, invalidKey("label", "名称必填，最多 40 个字")
	}
	if utf8.RuneCountInString(note) > DoHKeyNoteMax {
		return "", "", 0, invalidKey("note", "备注最多 200 个字")
	}
	if limit == 0 {
		limit = DefaultDoHKeyLimitPerHour
	}
	if limit < 1 || limit > DoHKeyLimitMax {
		return "", "", 0, invalidKey("limit_per_hour", "每小时上限必须是 1–1000000 的整数")
	}
	return label, note, limit, nil
}

// AdminDoHKeys 列出全部密钥（含已吊销）。
func (s *Service) AdminDoHKeys(ctx context.Context) ([]DoHKey, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return nil, err
	}
	rows, err := s.repo.ListDoHKeys(ctx)
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]DoHKey, len(rows))
	for i, r := range rows {
		out[i] = dohKeyFrom(r)
	}
	return out, nil
}

// AdminCreateDoHKey 新建一把密钥并返回明文（只此一次）。
func (s *Service) AdminCreateDoHKey(ctx context.Context, label, note string, limit int) (DoHKeyCreated, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return DoHKeyCreated{}, err
	}
	d, err := s.needDelivery()
	if err != nil {
		return DoHKeyCreated{}, err
	}
	label, note, limit, err = normalizeDoHKeyInput(label, note, limit)
	if err != nil {
		return DoHKeyCreated{}, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return DoHKeyCreated{}, errs.Wrap(errs.Internal, err)
	}
	token := dohKeyTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	var row repo.DoHKeyRow
	if err := s.tx.Do(ctx, func(ctx context.Context) error {
		r, err := s.repo.InsertDoHKey(ctx, repo.DoHKeyInsert{
			ID: uuid.Must(uuid.NewV7()), Label: label, KeyHash: sum[:], KeyHint: token[len(token)-4:], LimitPerHour: limit, Note: note,
		})
		if err != nil {
			if errors.Is(err, repo.ErrDuplicate) {
				return errs.Newf(errs.Conflict, "已有同名密钥")
			}
			return subErr(err)
		}
		row = r
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDoHKeyCreated, ResourceType: ResourceSubscriptionDoHKey, ResourceID: &r.ID,
			Data: map[string]any{"label": label, "limit_per_hour": limit, "note": note},
		})
	}); err != nil {
		return DoHKeyCreated{}, err
	}
	out := DoHKeyCreated{Key: dohKeyFrom(row), Token: token}
	prefix, err := s.pathPrefix(ctx, d)
	if err != nil {
		return DoHKeyCreated{}, err
	}
	if d.DoHBase != "" {
		out.URL = linkURL(d.DoHBase, prefix, token) + dohPath
	}
	for _, b := range d.DoHBackupBases {
		out.Backups = append(out.Backups, linkURL(b, prefix, token)+dohPath)
	}
	return out, nil
}

// AdminUpdateDoHKey 改一把密钥的每小时上限与备注（标签不改：要换名就新建、吊销旧的）。
func (s *Service) AdminUpdateDoHKey(ctx context.Context, id uuid.UUID, note string, limit int) (DoHKey, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return DoHKey{}, err
	}
	var out DoHKey
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		row, found, err := s.repo.DoHKeyByID(ctx, id)
		if err != nil {
			return subErr(err)
		}
		if !found {
			return errs.Newf(errs.NotFound, "密钥不存在")
		}
		_, note, limit, err := normalizeDoHKeyInput(row.Label, note, limit)
		if err != nil {
			return err
		}
		if row.Status != "active" {
			return errs.Newf(errs.Conflict, "密钥已吊销，不能修改")
		}
		if row.Note == note && row.LimitPerHour == limit {
			out = dohKeyFrom(row)
			return nil
		}
		if err := s.repo.UpdateDoHKey(ctx, id, limit, note); err != nil {
			return subErr(err)
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDoHKeyUpdated, ResourceType: ResourceSubscriptionDoHKey, ResourceID: &id,
			Data: map[string]any{
				"label":  row.Label,
				"before": map[string]any{"limit_per_hour": row.LimitPerHour, "note": row.Note},
				"after":  map[string]any{"limit_per_hour": limit, "note": note},
			},
		}); err != nil {
			return err
		}
		row.LimitPerHour, row.Note = limit, note
		out = dohKeyFrom(row)
		return nil
	})
	return out, err
}

// AdminRevokeDoHKey 吊销一把密钥（立即生效：下一次查询就回 404）；已吊销的重复调用不报错。
func (s *Service) AdminRevokeDoHKey(ctx context.Context, id uuid.UUID, reason string) error {
	if _, err := adminPrincipal(ctx); err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		row, found, err := s.repo.DoHKeyByID(ctx, id)
		if err != nil {
			return subErr(err)
		}
		if !found {
			return errs.Newf(errs.NotFound, "密钥不存在")
		}
		changed, err := s.repo.RevokeDoHKey(ctx, id, s.clock())
		if err != nil {
			return subErr(err)
		}
		if !changed {
			return nil
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDoHKeyRevoked, ResourceType: ResourceSubscriptionDoHKey, ResourceID: &id,
			Data: map[string]any{"label": row.Label, "reason": strings.TrimSpace(reason)},
		})
	})
}

// resolveKeyDoH 回答一次站点级密钥的 DoH 查询：前缀、密钥、状态不过一律 ErrPullDenied；
// 答案取自伪装域名表全表，不看任何订阅、套餐、权限组。
func (s *Service) resolveKeyDoH(ctx context.Context, d *Delivery, req DoHRequest) ([]byte, error) {
	family := render.UAFamily(reqmeta.From(ctx).UserAgent)
	ok, err := s.matchPrefix(ctx, d, req.Prefix)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(req.Token))
	var row repo.DoHKeyRow
	found := false
	if ok {
		if row, found, err = s.repo.DoHKeyByHash(ctx, sum[:]); err != nil {
			return nil, subErr(err)
		}
	}
	if !ok || !found || row.Status != "active" {
		s.recordUnauthenticated(ctx, d, family, FetchViaDoH)
		return nil, ErrPullDenied
	}
	if len(req.Msg) == 0 || len(req.Msg) > dohMaxMsg {
		return nil, ErrBadDNS
	}
	if err := d.Limiter.Allow(ctx, ratelimit.FixedWindow("sub_doh_key", row.LimitPerHour, time.Hour), row.ID.String()); err != nil {
		return nil, err
	}
	covers, err := s.covers.get(ctx, s.nodes, s.clock())
	if err != nil {
		return nil, err
	}
	byName, short := s.coverAnswers(ctx, covers, nil)
	// 最近使用时间只是展示用，写失败不影响回答
	_ = s.repo.TouchDoHKey(ctx, row.ID, s.clock(), dohKeyTouchGap)
	return answerCover(req.Msg, byName, dohTTLFor(short))
}
