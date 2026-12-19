package service

// 经通道退回上一版（xiaobai 12-10 批准，计划「节点升级重新设计」第 3 步）：升级出事时，面板经节点本来就连着的会话
// 发一条带 revert 的 Command.upgrade，节点自己把上一次在线升级之前的那一版（.prev）装回去；登录节点机只作后备。
// 三道限制：只回这台机器最近一次成功升级之前的那一版（取那条任务的 from_*）、只在那次升级结束后 48 小时内、
// 退回过一次就不能再退（最近一次任务变成了 revert）。节点与 root 助手各自再核一遍（.prev 在、48 小时内、
// 不是刚退回时换下来的那一版），面板这里的判断只是为了不发注定被拒的指令。
// 退回任务与升级任务同表（kind = revert，迁移 00229）、同一套状态与对账：Hello 自报摘要等于退回到的那一版就成功。

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/fleet/model"
	"github.com/aegispanel/aegis/internal/module/fleet/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// RevertWindow 是升级之后还能经通道退回的时长；节点端 pdnd/upgrade 的 RevertWindow 同值，以节点为准。
const RevertWindow = 48 * time.Hour

// 不能退回的原因码（只出现在退回接口的结果里，给运维脚本看；后台页面不调这个接口）。
// 另外照用 not_found、not_connected、in_progress 三个升级原因码。
const (
	RevertBlockNoSupport = "no_revert_support" // 节点端没协商 revert_v1（版本不带这项功能，或不能在线升级）
	RevertBlockNothing   = "nothing_to_revert" // 最近一次任务不是 48 小时内成功的升级、没记下升级前的版本，或现在跑的不是那次升级的目标
	// RevertBlockBackupInvalid：节点自检报回退副本无效、与那次升级之前的版本对不上，或该有却没有
	RevertBlockBackupInvalid = "backup_invalid"
)

// revertBlock 判一台连着的机器能不能退回：能退回时返回它最近一次成功的升级任务（退回到它的 from_*）。
func revertBlock(si SessionUpgradeInfo, latest *model.ServerUpgrade, now time.Time) (*model.ServerUpgrade, string) {
	switch {
	case latest != nil && upgradeOpen(latest.Status):
		return nil, UpgradeBlockInProgress
	case !si.RevertV1:
		return nil, RevertBlockNoSupport
	case latest == nil || latest.Kind != "upgrade" || latest.Status != UpgradeSucceeded || latest.FinishedAt == nil,
		now.Sub(*latest.FinishedAt) > RevertWindow,
		latest.FromVersion == nil || latest.FromSHA256 == nil || *latest.FromSHA256 == latest.TargetSHA256,
		si.BinarySHA256 == nil || *si.BinarySHA256 != latest.TargetSHA256:
		return nil, RevertBlockNothing
	}
	if si.PreflightV1 {
		v := preflightView(si, latest, now)
		if v.block != "" {
			return nil, v.block
		}
		if v.backupBad {
			return nil, RevertBlockBackupInvalid
		}
		if v.Backup != "verified" {
			return nil, RevertBlockNothing
		}
	}
	return latest, ""
}

// 所有机器都不能退时，不能让旧版的不支持盖掉自检拒绝，否则运维脚本会改走 SSH。
func revertRank(reason string) int {
	switch reason {
	case UpgradeBlockInProgress:
		return 0
	case RevertBlockNoSupport:
		return 2
	}
	return 1
}

// RequestReverts 批量发起经通道退回：参数与 RequestUpgrades 相同（instanceIDs 非空时只退这几台机器）。
// 逐台服务器看它连着的机器，能退回的在一个事务里各建一条 revert 任务、写审计，提交后经各自的会话下发。
// 结果的 TargetVersion 为空：各台退回到的版本可能不同，看任务行的 target_version。
func (s *Service) RequestReverts(ctx context.Context, serverIDs, instanceIDs []uuid.UUID) (UpgradeBatch, error) {
	ids := uniqueUUIDsInOrder(serverIDs)
	if len(ids) == 0 || len(ids) > UpgradeBatchMax {
		return UpgradeBatch{}, errs.Invalid(map[string]string{"server_ids": "一次选 1 到 50 台服务器"})
	}
	only := make(map[uuid.UUID]bool, len(instanceIDs))
	for _, id := range instanceIDs {
		only[id] = true
	}
	if len(only) > UpgradeBatchMax {
		return UpgradeBatch{}, errs.Invalid(map[string]string{"instance_ids": "一次最多选 50 台机器"})
	}
	release, lockErr := s.lockJobCreation()
	if lockErr != nil {
		return UpgradeBatch{}, lockErr
	}
	defer release()
	return s.createReverts(ctx, ids, only, "")
}

// createReverts 给 ids 里每台服务器能退回的机器各建一条 revert 任务，提交后经会话下发（only 非空时只看这几台机器）。
// 不限台数；调用方持着建任务的锁。ctx 里已有事务时加入它（下发仍在最外层提交之后）。
// source 非空时是程序发起的（rollout：收敛停发时自动退回，rollout_dispatch.go）：记进审计，一条任务都没建上时不留审计
// （人发起的没建上也记，看得出有人试过；程序每拍都会来，退不了的不每拍记一条）。
func (s *Service) createReverts(ctx context.Context, ids []uuid.UUID, only map[uuid.UUID]bool, source string) (UpgradeBatch, error) {
	now := s.now()
	var createdBy *uuid.UUID
	if p, ok := authn.From(ctx); ok && p.UserID != uuid.Nil {
		u := p.UserID
		createdBy = &u
	}
	results := make([]UpgradeResult, len(ids))
	for i, id := range ids {
		results[i].ServerID = id
	}

	var batch UpgradeBatch
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		rows, err := s.servers.UpgradeServers(ctx, ids)
		if err != nil {
			return err
		}
		known := make(map[uuid.UUID]bool, len(rows))
		for _, m := range rows {
			known[m.ID] = true
		}
		latestRows, err := s.repo.LatestExecutedUpgrades(ctx, ids)
		if err != nil {
			return err
		}
		latest := make(map[uuid.UUID]*model.ServerUpgrade, len(latestRows))
		for i := range latestRows {
			latest[latestRows[i].InstanceID] = &latestRows[i]
		}

		type candidate struct {
			insert repo.ServerUpgradeInsert
			idx    int
		}
		var candidates []candidate
		streams := make(map[uuid.UUID]string)
		for i, id := range ids {
			if !known[id] {
				results[i].Reason = UpgradeBlockNotFound
				continue
			}
			reason := UpgradeBlockNotConnected
			for _, si := range s.servers.UpgradeSessions(id) {
				if len(only) > 0 && !only[si.InstanceID] {
					continue
				}
				job, r := revertBlock(si, latest[si.InstanceID], now)
				if r != "" {
					if reason == UpgradeBlockNotConnected || revertRank(r) < revertRank(reason) {
						reason = r
					}
					continue
				}
				reason = ""
				streams[si.InstanceID] = si.SessionID
				candidates = append(candidates, candidate{
					insert: repo.ServerUpgradeInsert{
						ServerID:      id,
						InstanceID:    si.InstanceID,
						Kind:          "revert",
						TargetVersion: *job.FromVersion,
						TargetSerial:  job.TargetSerial,
						TargetSHA256:  *job.FromSHA256,
						FromVersion:   si.AgentVersion,
						FromSHA256:    si.BinarySHA256,
						CreatedBy:     createdBy,
						CreatedAt:     now,
						DeadlineAt:    now.Add(UpgradeDeadline),
					},
					idx: i,
				})
			}
			results[i].Reason = reason
		}

		inserts := make([]repo.ServerUpgradeInsert, len(candidates))
		for i, c := range candidates {
			inserts[i] = c.insert
		}
		created, err := s.repo.InsertServerUpgrades(ctx, inserts)
		if err != nil {
			return err
		}
		type dispatch struct {
			serverID, instanceID, jobID uuid.UUID
			idx                         int
		}
		var sends []dispatch
		var audited []map[string]any
		for _, c := range candidates {
			jobID, ok := created[c.insert.InstanceID]
			if !ok {
				continue // 同一台机器的另一次发起抢先建了任务
			}
			results[c.idx].OK = true
			sends = append(sends, dispatch{serverID: c.insert.ServerID, instanceID: c.insert.InstanceID, jobID: jobID, idx: c.idx})
			audited = append(audited, map[string]any{
				"server_id": c.insert.ServerID.String(), "instance_id": c.insert.InstanceID.String(),
				"to_version": c.insert.TargetVersion, "from_version": c.insert.FromVersion,
			})
		}
		for i := range results {
			if !results[i].OK && results[i].Reason == "" {
				results[i].Reason = UpgradeBlockInProgress
			}
		}
		batch = UpgradeBatch{Results: results}
		if len(sends) == 0 && source != "" {
			return nil
		}
		// 每次退回都留审计（xiaobai 批准时的条件之一「用一次记一次」）；人发起的没建上任务也记，看得出有人试过
		data := map[string]any{
			"machines":       audited,
			"machine_filter": len(only) > 0,
			"requested":      len(ids),
		}
		if source != "" {
			data["source"] = source
		}
		if err := s.audit.Write(ctx, auditsvc.Event{Action: "server.revert_requested", ResourceType: "server_set", Data: data}); err != nil {
			return err
		}
		if len(sends) == 0 {
			return nil
		}

		tx.AfterCommit(ctx, "node:revert_dispatch", func(ctx context.Context) {
			log := plog.From(ctx)
			sentAny := make(map[int]bool, len(ids))
			touched := make(map[uuid.UUID]bool, len(ids))
			for _, d := range sends {
				touched[d.serverID] = true
				fields := []zap.Field{zap.String("server_id", d.serverID.String()), zap.String("instance_id", d.instanceID.String()), zap.String("job_id", d.jobID.String())}
				cmd := UpgradeCommand{JobID: d.jobID, SessionID: streams[d.instanceID], ConfirmWithinSec: UpgradeConfirmWithinSec, Revert: true}
				if s.servers.SendUpgrade(d.serverID, d.instanceID, cmd) {
					sentAny[d.idx] = true
					if err := s.repo.MarkServerUpgradeSent(ctx, d.jobID, s.now()); err != nil {
						log.Warn("标记退回任务已下发失败", append(fields, zap.Error(err))...)
					}
					log.Warn("已经通道下发退回上一版", fields...)
					continue
				}
				reason := UpgradeBlockNotConnected
				if _, err := s.repo.FinishServerUpgrade(ctx, d.jobID, d.serverID, d.instanceID, []string{UpgradeSent}, UpgradeFailed, &reason, nil, s.now()); err != nil {
					log.Warn("下发失败时结束退回任务失败", append(fields, zap.Error(err))...)
				}
			}
			for _, d := range sends {
				if !sentAny[d.idx] {
					batch.Results[d.idx].OK = false
					batch.Results[d.idx].Reason = UpgradeBlockNotConnected
				}
			}
			for _, id := range ids {
				if touched[id] {
					s.servers.ServerChanged(ctx, id)
				}
			}
		})
		return nil
	})
	if err != nil {
		return UpgradeBatch{}, err
	}
	return batch, nil
}
