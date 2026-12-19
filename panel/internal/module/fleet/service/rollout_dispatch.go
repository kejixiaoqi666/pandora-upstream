package service

// 节点端收敛的下发（mode = on）：一拍里按 planRollout 的结论给要发的机器建升级任务并经会话下发，
// 停发时把节点起不来的机器经通道退回上一版。建任务、下发、对账都沿用按机器的任务（upgrades.go 的 createUpgrades、
// reverts.go 的 createReverts），这里只管「在锁里重算一遍再发」。规格见 .agents/rules/module-fleet.md「收敛」。

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// actRollout 在 mode = on 时执行这一拍的结论。view 是不持锁算的，只用来决定要不要去抢锁（绝大多数拍没有要发、要退的）；
// 发给谁、退谁都在 applyRollout 的锁里重算，不用 view 里的名单。
func (s *Service) actRollout(ctx context.Context, view RolloutView) error {
	if view.Config.Mode != RolloutOn {
		return nil
	}
	if len(view.Plan.Sends()) == 0 && len(view.Plan.reverts()) == 0 {
		return nil
	}
	return s.applyRollout(ctx)
}

// reverts 是停发时要经通道退回的机器。
func (p RolloutPlan) reverts() []RolloutMachineView {
	var out []RolloutMachineView
	for _, m := range p.Machines {
		if m.Revert {
			out = append(out, m)
		}
	}
	return out
}

// rolloutPick 把一组机器拆成 createUpgrades、createReverts 要的两个参数：所属的服务器（去重、按出现的先后）与机器集合。
func rolloutPick(machines []RolloutMachineView) ([]uuid.UUID, map[uuid.UUID]bool) {
	serverIDs := make([]uuid.UUID, 0, len(machines))
	only := make(map[uuid.UUID]bool, len(machines))
	for _, m := range machines {
		serverIDs = append(serverIDs, m.ServerID)
		only[m.InstanceID] = true
	}
	return uniqueUUIDsInOrder(serverIDs), only
}

// applyRollout 持建任务的锁与 publication 读锁（同 RequestUpgrades），在事务里锁住设置行、重读事实重算一遍，
// 给结论里要发的机器建升级任务、给要退回的机器建退回任务，提交后下发。
// 锁住设置行是为了和改设置互斥：关总开关（set --mode off）、换目标要么在这之前生效（这里看到的就不是 on 或是新目标），
// 要么排在任务建完之后。重算是因为不持锁算出的结论到这里可能已经过时（别的入口刚给同一批机器建了任务、目标被撤回、
// 机器被人升到了别的版本）。发的是归档里的目标包，不是面板安装目录里现在的那份。
// 退回只给判定标了 Revert 的机器（在目标上、节点起不来、还没退过），createReverts 还会逐台按 revertBlock 再核；
// 建上退回任务后下一拍这台的事实里就有了退回记录，不会发第二次。退回不限台数。
func (s *Service) applyRollout(ctx context.Context) error {
	if s.pdnd.origin == "" {
		return errs.Wrap(errs.Unavailable, errors.New("节点端安装分发没有装配（UsePdndDist）"))
	}
	release, err := s.lockJobCreation()
	if err != nil {
		return err
	}
	defer release()
	s.publication.RLock()
	defer s.publication.RUnlock()

	var upgraded, reverted UpgradeBatch
	var target string
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		cfg, err := s.loadRolloutConfig(ctx, true)
		if err != nil || cfg.Mode != RolloutOn {
			return err
		}
		in, err := s.rolloutFacts(ctx, cfg)
		if err != nil {
			return err
		}
		plan := planRollout(in)
		target = cfg.TargetVersion
		if sends := plan.Sends(); len(sends) > 0 {
			ids, only := rolloutPick(sends)
			if upgraded, err = s.createUpgrades(ctx, in.Target, cfg.TargetManifestSHA, ids, only, "rollout"); err != nil {
				return err
			}
		}
		if reverts := plan.reverts(); len(reverts) > 0 {
			ids, only := rolloutPick(reverts)
			if reverted, err = s.createReverts(ctx, ids, only, "rollout"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// 提交后的下发已经跑完（tx.Do 返回前执行），Results 是最终结果
	if sent, rejected := rolloutOutcome(upgraded); len(sent)+len(rejected) > 0 {
		plog.From(ctx).Info("节点收敛已下发升级", zap.String("target_version", target),
			zap.Strings("server_ids", sent), zap.Strings("rejected", rejected))
	}
	if sent, _ := rolloutOutcome(reverted); len(sent) > 0 {
		plog.From(ctx).Warn("节点收敛停发，已把节点起不来的机器经通道退回上一版", zap.String("target_version", target),
			zap.Strings("server_ids", sent))
	}
	return nil
}

// rolloutOutcome 把一次批量的结果分成建上并发出去的服务器与没发成的（服务器 id:原因码）。
func rolloutOutcome(batch UpgradeBatch) (sent, rejected []string) {
	for _, r := range batch.Results {
		if r.OK {
			sent = append(sent, r.ServerID.String())
		} else {
			rejected = append(rejected, r.ServerID.String()+":"+r.Reason)
		}
	}
	return sent, rejected
}
