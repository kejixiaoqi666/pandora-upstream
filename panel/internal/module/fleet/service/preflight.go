package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/fleet/model"
)

// UpgradePreflight 来自当前流最后一拍心跳，Received 用面板收包时间。
type UpgradePreflight struct {
	Process, Backup, PreviousSHA256 string
	RemainingSec                    uint32
	Received                        time.Time
	AutoDeferred                    bool // 只有节点明确要求暂缓才置位，旧节点仍可引导升级
}

type PreflightView struct {
	Process, Backup string
	CheckedAt       *time.Time
	// block 非空时升级和退回都拦（自检还没到、上一代没排空）
	block string
	// backupBad：回退副本无效、对不上，或该有却没有。只拦退回，不拦升级：助手换装时总是用现装覆盖 .prev
	// （pdnd/upgrade/helper.go 的 install），旧副本好坏不影响这次升级，升完副本就是对的。
	// 拦升级的话，旧版节点升级失败一次（.prev 变成与现装相同）就再也升不上修了这个问题的版本。
	backupBad bool
}

// 只有出现过未执行的推迟任务才另查一次，避免把它当成覆盖副本的那次升级。
func (s *Service) checkedSessions(ctx context.Context, ids []uuid.UUID, rows []model.ServerUpgrade) (map[uuid.UUID][]SessionUpgradeInfo, error) {
	for _, row := range rows {
		if row.Status == UpgradeFailed && row.ReasonCode != nil && (*row.ReasonCode == "draining" || *row.ReasonCode == "busy") {
			var err error
			rows, err = s.repo.LatestExecutedUpgrades(ctx, ids)
			if err != nil {
				return nil, err
			}
			break
		}
	}
	latest := make(map[uuid.UUID]*model.ServerUpgrade, len(rows))
	for i := range rows {
		latest[rows[i].InstanceID] = &rows[i]
	}
	out := make(map[uuid.UUID][]SessionUpgradeInfo, len(ids))
	for _, id := range ids {
		for _, si := range s.servers.UpgradeSessions(id) {
			si.check = preflightView(si, latest[si.InstanceID], s.now())
			out[id] = append(out[id], si)
		}
	}
	return out, nil
}

func preflightView(si SessionUpgradeInfo, last *model.ServerUpgrade, now time.Time) *PreflightView {
	if !si.PreflightV1 {
		// 旧节点仍须能安装首个带自检的版本，不能把兼容路径标成自检通过。
		return &PreflightView{Process: "legacy", Backup: "unknown"}
	}
	r := si.Report
	v := &PreflightView{Process: "unknown", Backup: "unknown", block: "preflight_unknown"}
	if r.Received.IsZero() || now.Before(r.Received) || now.Sub(r.Received) >= 90*time.Second {
		return v
	}
	v.CheckedAt = &r.Received
	switch r.Process {
	case "draining":
		v.Process, v.block = "draining", "draining"
	case "clear":
		v.Process = "clear"
	default:
		return v
	}
	// 首装没有副本正常；不能拿过期或无效的副本退回，但不因此阻断下一次正常升级。
	expect := last != nil && last.Kind == "upgrade" && last.Status == UpgradeSucceeded && last.FinishedAt != nil && si.BinarySHA256 != nil && last.TargetSHA256 == *si.BinarySHA256
	switch r.Backup {
	case "missing", "invalid":
		if r.PreviousSHA256 != "" || r.RemainingSec != 0 {
			return v
		}
		v.Backup = r.Backup
	case "present":
		if !sha256Hex.MatchString(r.PreviousSHA256) || time.Duration(r.RemainingSec)*time.Second > RevertWindow {
			return v
		}
		switch {
		case si.BinarySHA256 != nil && *si.BinarySHA256 == r.PreviousSHA256:
			v.Backup = "invalid"
		case !expect || last.FromSHA256 == nil:
			v.Backup = "unverified"
		case *last.FromSHA256 != r.PreviousSHA256:
			v.Backup = "mismatch"
		case now.Sub(*last.FinishedAt) >= RevertWindow || now.Sub(r.Received) >= time.Duration(r.RemainingSec)*time.Second:
			v.Backup = "expired"
		default:
			v.Backup = "verified"
		}
	default:
		return v
	}
	if v.Process == "clear" && si.BinarySHA256 != nil {
		v.block = ""
		v.backupBad = v.Backup == "invalid" || v.Backup == "mismatch" || (expect && v.Backup == "missing")
	}
	return v
}
