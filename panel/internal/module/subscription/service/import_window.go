package service

// 订阅导入限时（防泄露，用户 12-08 定）：后台「订阅附加设置」开了 import_guard 后，第三方客户端只能在导入窗口内拉到订阅。
// 窗口由用户在用户端点「添加到 App / 复制链接」打开（MyOpenImport），后台复制链接（AdminReveal）也会打开。
// 只关「导入」：链接不换、节点身份（proxy_uuid）不动，已经导入的客户端里的节点照常能连，只是不能再更新订阅，
// 想再导入或更新就回用户端再点一次。开着时用户端不能自助换链接（两者冲突：换链接会让已导入的节点全部失效）。
// 自家客户端（带 X-Pandora-Core-Types 头）、分销订阅、私有 DoH 不受影响（拉取判定见 pull.go 的 importGuarded）。

import (
	"context"
	"time"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ImportWindow 是导入限时的设置与这一份的窗口。Mode 为 off 时其余字段无意义。
type ImportWindow struct {
	// Mode 是 settingssvc.ImportGuardOff / First / Window
	Mode    string
	Minutes int
	// OpenUntil 是窗口关到什么时候；nil 表示没开
	OpenUntil *time.Time
}

// Guarded 报告导入限时是否开着。
func (w ImportWindow) Guarded() bool { return w.Mode != "" && w.Mode != settingssvc.ImportGuardOff }

// ErrRotateImportGuard 是导入限时开着时用户端换链接：两者冲突（换链接会换节点身份，已导入的客户端全部失效）。
var ErrRotateImportGuard = errs.Newf(errs.Conflict, "已开启订阅防泄露，不能自助换新链接；需要时请联系客服")

// importGuardOf 读导入限时设置（每次现读，不缓存：后台关掉后马上生效）。
func (s *Service) importGuardOf(ctx context.Context, d *Delivery) (ImportWindow, error) {
	cfg, err := d.Settings.SubscriptionDelivery(ctx)
	if err != nil {
		return ImportWindow{}, err
	}
	return ImportWindow{Mode: cfg.ImportGuard, Minutes: cfg.ImportGuardMinutes}, nil
}

// openImportLocked 在调用方事务里给一份订阅的有效凭据开导入窗口；没开限时什么都不做。返回窗口的关闭时刻。
func (s *Service) openImportLocked(ctx context.Context, w ImportWindow, subID uuid.UUID) (*time.Time, error) {
	if !w.Guarded() {
		return nil, nil
	}
	cred, ok, err := s.repo.ActiveCredential(ctx, subID)
	if err != nil {
		return nil, subErr(err)
	}
	if !ok {
		return nil, ErrNotFound
	}
	until := s.clock().Add(time.Duration(w.Minutes) * time.Minute).UTC()
	if _, err := s.repo.OpenImport(ctx, cred.ID, until); err != nil {
		return nil, subErr(err)
	}
	return &until, nil
}

// MyOpenImport 是用户端点「添加到 App / 复制链接」：给本人这一份开导入窗口（没开限时直接回 off）。写一条审计。
func (s *Service) MyOpenImport(ctx context.Context, subID uuid.UUID) (ImportWindow, error) {
	p, err := principal(ctx)
	if err != nil {
		return ImportWindow{}, err
	}
	d, err := s.needDelivery()
	if err != nil {
		return ImportWindow{}, err
	}
	w, err := s.importGuardOf(ctx, d)
	if err != nil {
		return ImportWindow{}, err
	}
	if !w.Guarded() {
		return w, nil
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		sub, err := s.loadSub(ctx, subID, &p.UserID, repo.NoLock)
		if err != nil {
			return err
		}
		if w.OpenUntil, err = s.openImportLocked(ctx, w, sub.ID); err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionImportOpened, sub.ID, map[string]any{"mode": w.Mode, "minutes": w.Minutes})
	})
	if err != nil {
		return ImportWindow{}, err
	}
	return w, nil
}
