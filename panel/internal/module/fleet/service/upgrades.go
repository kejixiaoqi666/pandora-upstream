package service

// 节点在线升级：前置检查 → 事务建任务 → 提交后经会话下发 Command.upgrade → 节点回报与 Hello 对账 → 超时巡检。
// 信任根在节点，面板只搬运发布清单与签名（目标版本见 pdnd_manifest.go）。

import (
	"context"
	"errors"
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

const upgradeWatchBatch = 500

// upgradeFacts 是判断一台机器能不能升级要的事实。
type upgradeFacts struct {
	// Ready 是服务器处于就绪状态
	Ready bool
	// Online：这台机器有在途会话（Session 才有值）
	Online  bool
	Session SessionUpgradeInfo
	// OpenJob：这台机器有未结束的任务
	OpenJob bool
}

// upgradeBlock 返回这台机器要用的产物与不能升级的原因码（空串 = 能升级）。
func upgradeBlock(t PdndTarget, f upgradeFacts) (PdndTargetArtifact, string) {
	if f.OpenJob {
		return PdndTargetArtifact{}, UpgradeBlockInProgress
	}
	if !t.Available {
		return PdndTargetArtifact{}, t.Reason
	}
	if !f.Ready {
		return PdndTargetArtifact{}, UpgradeBlockNotReady
	}
	if !f.Online {
		return PdndTargetArtifact{}, UpgradeBlockNotConnected
	}
	if !f.Session.UpgradeV1 {
		return PdndTargetArtifact{}, UpgradeBlockNoSupport
	}
	art, ok := t.Artifacts[pdndArchKey(f.Session.Arch)]
	if !ok {
		return PdndTargetArtifact{}, UpgradeBlockArchUnsupported
	}
	if !art.Available {
		reason := art.Reason
		if reason == "" {
			reason = UpgradeBlockBinaryMismatch
		}
		return PdndTargetArtifact{}, reason
	}
	if f.Session.BinarySHA256 != nil && *f.Session.BinarySHA256 == art.SHA256 {
		return PdndTargetArtifact{}, UpgradeBlockUpToDate
	}
	if f.Session.BuildSerial >= t.Serial {
		return PdndTargetArtifact{}, UpgradeBlockSerialNotNewer
	}
	if f.Session.PreflightV1 {
		if f.Session.check == nil {
			return PdndTargetArtifact{}, "preflight_unknown"
		}
		if f.Session.check.block != "" {
			return PdndTargetArtifact{}, f.Session.check.block
		}
	}
	return art, ""
}

// machineUpgrade 是一台能升的机器与它要用的产物。
type machineUpgrade struct {
	Session  SessionUpgradeInfo
	Artifact PdndTargetArtifact
}

// blockRank 定几台机器都不能升时服务器显示谁的原因：正在升级的最先，其次是要人处理的（不支持、架构、产物），已是最新的最后。
func blockRank(reason string) int {
	switch reason {
	case UpgradeBlockInProgress:
		return 0
	case UpgradeBlockUpToDate, UpgradeBlockSerialNotNewer:
		return 2
	default:
		return 1
	}
}

// serverUpgradePlan 逐台连着的机器判能不能升，返回能升的（与 sessions 同序）；一台都不能时返回服务器的原因码。
// open 是这台服务器下有未结束任务的机器。一台都没连着时按「没在线会话」判（有机器的任务没结束时仍是 in_progress）。
// 没连着的机器不在这里：它们重新连上后服务器又显示「可升到」，下一次发起时补上。
// only 非空时只看这几台机器（按机器升级）：选中的机器一台都没连着时同样按「没在线会话」判（选中的有未结束任务时是 in_progress）。
func serverUpgradePlan(t PdndTarget, m UpgradeServer, sessions []SessionUpgradeInfo, open, only map[uuid.UUID]bool) ([]machineUpgrade, string) {
	if len(only) > 0 {
		picked := make([]SessionUpgradeInfo, 0, len(sessions))
		for _, si := range sessions {
			if only[si.InstanceID] {
				picked = append(picked, si)
			}
		}
		sessions = picked
		pickedOpen := make(map[uuid.UUID]bool, len(open))
		for id := range open {
			if only[id] {
				pickedOpen[id] = true
			}
		}
		open = pickedOpen
	}
	if len(sessions) == 0 {
		_, reason := upgradeBlock(t, upgradeFacts{Ready: m.Ready, OpenJob: len(open) > 0})
		return nil, reason
	}
	var out []machineUpgrade
	reason := ""
	for _, si := range sessions {
		art, r := upgradeBlock(t, upgradeFacts{Ready: m.Ready, Online: true, Session: si, OpenJob: open[si.InstanceID]})
		if r == "" {
			out = append(out, machineUpgrade{Session: si, Artifact: art})
			continue
		}
		if reason == "" || blockRank(r) < blockRank(reason) {
			reason = r
		}
	}
	if len(out) > 0 {
		return out, ""
	}
	return nil, reason
}

// upgradeRollbackFailed 是节点回报的「装回旧版失败」：要上机处理，汇总时排在别的失败前面。
const upgradeRollbackFailed = "rollback_failed"

// jobRank 定一次发起的几台机器汇总成服务器的结果时谁说了算：没结束的最先，其次是要人上机的（装回旧版失败、超时），
// 再是失败、已装回旧版，全部成功才算成功。
func jobRank(m model.ServerUpgrade) int {
	switch m.Status {
	case UpgradeSent:
		return 0
	case UpgradeStaged:
		return 1
	case UpgradeFailed:
		if m.ReasonCode != nil && *m.ReasonCode == upgradeRollbackFailed {
			return 2
		}
		return 4
	case UpgradeTimedOut:
		return 3
	case UpgradeRolledBack:
		return 5
	default:
		return 6
	}
}

// rollupJobs 把一台服务器各台机器最近一次任务（LatestInstanceUpgrades）汇总成这台服务器的「最近一次升级」：
// 看目标版本与最晚那次发起相同的各台（重叠发起时，较早那次的失败不会被后来只补另一台的成功盖掉）和仍没结束的任务；
// 状态、原因与 id 取 jobRank 最前的那台，目标版本取最晚那次发起的，更新时间取最晚的。rows 为空返回 false。
func rollupJobs(rows []model.ServerUpgrade) (ServerUpgradeJob, bool) {
	if len(rows) == 0 {
		return ServerUpgradeJob{}, false
	}
	latest := rows[0]
	for _, r := range rows[1:] {
		if r.CreatedAt.After(latest.CreatedAt) {
			latest = r
		}
	}
	var pick *model.ServerUpgrade
	var updated time.Time
	for i := range rows {
		r := &rows[i]
		if r.TargetVersion != latest.TargetVersion && !upgradeOpen(r.Status) {
			continue
		}
		if v := upgradeJobView(*r); v.UpdatedAt.After(updated) {
			updated = v.UpdatedAt
		}
		if pick == nil || jobRank(*r) < jobRank(*pick) {
			pick = r
		}
	}
	j := upgradeJobView(*pick)
	j.TargetVersion = latest.TargetVersion
	j.UpdatedAt = updated
	return j, true
}

func upgradeJobView(m model.ServerUpgrade) ServerUpgradeJob {
	updated := m.CreatedAt
	for _, t := range []*time.Time{m.SentAt, m.StagedAt, m.FinishedAt} {
		if t != nil && t.After(updated) {
			updated = *t
		}
	}
	return ServerUpgradeJob{
		ID:            m.ID,
		Status:        m.Status,
		TargetVersion: m.TargetVersion,
		ReasonCode:    m.ReasonCode,
		UpdatedAt:     updated,
	}
}

func upgradeOpen(status string) bool {
	return status == UpgradeSent || status == UpgradeStaged
}

func pdndTargetReasonText(code string) string {
	switch code {
	case UpgradeBlockManifestMissing:
		return "面板上没有节点端发布清单"
	case UpgradeBlockSignatureMissing:
		return "面板上没有有效的发布清单签名"
	case UpgradeBlockManifestInvalid:
		return "发布清单格式不对"
	case UpgradeBlockBinaryMismatch:
		return "面板托管的节点端程序与发布清单不符"
	case UpgradeBlockWithdrawn:
		return "该节点版本已撤回"
	default:
		return code
	}
}

// upgradesByServer 把各台机器最近一次任务按服务器分组。
func upgradesByServer(rows []model.ServerUpgrade) map[uuid.UUID][]model.ServerUpgrade {
	out := make(map[uuid.UUID][]model.ServerUpgrade)
	for _, r := range rows {
		out[r.ServerID] = append(out[r.ServerID], r)
	}
	return out
}

// openInstances 是有未结束任务的机器。
func openInstances(rows []model.ServerUpgrade) map[uuid.UUID]bool {
	out := make(map[uuid.UUID]bool)
	for _, r := range rows {
		if upgradeOpen(r.Status) {
			out[r.InstanceID] = true
		}
	}
	return out
}

// liveInstanceUpgrades 是这些服务器下每台在役机器最近一次升级任务：已下线（吊销、换机）的机器不再算，
// 它留下的失败/超时任务不掺进服务器的汇总与「有任务在跑」判断。下线与否问 node（身份表归 node）。
func (s *Service) liveInstanceUpgrades(ctx context.Context, serverIDs []uuid.UUID) ([]model.ServerUpgrade, error) {
	rows, err := s.repo.LatestInstanceUpgrades(ctx, serverIDs)
	if err != nil || len(rows) == 0 {
		return rows, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.InstanceID
	}
	retired, err := s.servers.RetiredInstances(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(retired) == 0 {
		return rows, nil
	}
	out := rows[:0]
	for _, r := range rows {
		if !retired[r.InstanceID] {
			out = append(out, r)
		}
	}
	return out, nil
}

// ServerUpgradeViews 给后台列表与详情（node 的 ListServers、GetServer 调）：一次读清单、一条 SQL 读各台机器最近的任务、会话事实在内存拼。
func (s *Service) ServerUpgradeViews(ctx context.Context, servers []UpgradeServer) (map[uuid.UUID]ServerUpgradeOption, map[uuid.UUID]ServerUpgradeJob, error) {
	opts := make(map[uuid.UUID]ServerUpgradeOption)
	jobs := make(map[uuid.UUID]ServerUpgradeJob)
	if len(servers) == 0 {
		return opts, jobs, nil
	}
	ids := make([]uuid.UUID, len(servers))
	for i, m := range servers {
		ids[i] = m.ID
	}
	t := s.PdndTarget(ctx)
	rows, err := s.liveInstanceUpgrades(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	byServer := upgradesByServer(rows)
	sessions, err := s.checkedSessions(ctx, ids, rows)
	if err != nil {
		return nil, nil, err
	}
	for _, m := range servers {
		if j, ok := rollupJobs(byServer[m.ID]); ok {
			jobs[m.ID] = j
		}
		plan, reason := serverUpgradePlan(t, m, sessions[m.ID], openInstances(byServer[m.ID]), nil)
		// 按服务器下发会覆盖计划里的每台机器，有一台请求暂缓就等。已是目标版本的不参与。
		deferred := reason == "draining"
		for _, machine := range plan {
			if machine.Session.Report.AutoDeferred {
				deferred = true
				break
			}
		}
		opts[m.ID] = ServerUpgradeOption{
			Available:     reason == "",
			AutoDeferred:  deferred,
			TargetVersion: t.Version,
			Reason:        reason,
		}
	}
	return opts, jobs, nil
}

// InstanceUpgradeViews 是这台服务器下每台机器「能不能升级」与最近一次升级任务（后台机器列表；node 的 ServerInstances 调），键是机器 id。
// 能不能升与服务器的口径相同（upgradeBlock），只是逐台给：没连着的机器是「没在线会话」，有未结束任务的是 in_progress。
// instanceIDs 是要给出「能不能升级」的机器（列表里的全部）；任务按库里有的给。
func (s *Service) InstanceUpgradeViews(ctx context.Context, m UpgradeServer, instanceIDs []uuid.UUID) (map[uuid.UUID]ServerUpgradeOption, map[uuid.UUID]ServerUpgradeJob, error) {
	rows, err := s.liveInstanceUpgrades(ctx, []uuid.UUID{m.ID})
	if err != nil {
		return nil, nil, err
	}
	jobs := make(map[uuid.UUID]ServerUpgradeJob, len(rows))
	for _, r := range rows {
		jobs[r.InstanceID] = upgradeJobView(r)
	}
	open := openInstances(rows)
	checked, err := s.checkedSessions(ctx, []uuid.UUID{m.ID}, rows)
	if err != nil {
		return nil, nil, err
	}
	sessions := make(map[uuid.UUID]SessionUpgradeInfo)
	for _, si := range checked[m.ID] {
		sessions[si.InstanceID] = si
	}
	t := s.PdndTarget(ctx)
	opts := make(map[uuid.UUID]ServerUpgradeOption, len(instanceIDs))
	for _, id := range instanceIDs {
		si, online := sessions[id]
		_, reason := upgradeBlock(t, upgradeFacts{Ready: m.Ready, Online: online, Session: si, OpenJob: open[id]})
		opts[id] = ServerUpgradeOption{Available: reason == "", TargetVersion: t.Version, Reason: reason, Preflight: si.check}
	}
	return opts, jobs, nil
}

// RequestUpgrades 批量发起在线升级：逐台服务器判前置，过了前置的给它每台能升的机器在一个事务里各建一条任务，
// 提交后经各台机器的会话下发。一台服务器有一台机器建上并排上了发送就算 OK。
// instanceIDs 非空时只升这几台机器（按机器升级）：每台服务器只看它下面被选中的机器，没选中的不动；
// 选中的机器不在任何一台所列服务器下时，那台服务器按「没在线会话」回（面板只认得连着的机器属于哪台服务器）。
func (s *Service) RequestUpgrades(ctx context.Context, serverIDs, instanceIDs []uuid.UUID) (UpgradeBatch, error) {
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
	if s.pdnd.origin == "" {
		return UpgradeBatch{}, errs.Wrap(errs.Unavailable, errors.New("节点端安装分发没有装配（UsePdndDist）"))
	}
	release, lockErr := s.lockJobCreation()
	if lockErr != nil {
		return UpgradeBatch{}, lockErr
	}
	defer release()
	s.publication.RLock()
	defer s.publication.RUnlock()
	t := s.PdndTarget(ctx)
	if !t.Available {
		return UpgradeBatch{}, errs.Newf(errs.Conflict, "现在不能在线升级："+pdndTargetReasonText(t.Reason))
	}
	manifestSHA, pinErr := s.pin(ctx, t)
	if pinErr != nil {
		return UpgradeBatch{}, errs.Wrap(errs.Unavailable, pinErr)
	}
	return s.createUpgrades(ctx, t, manifestSHA, ids, only, "")
}

// createUpgrades 给 ids 里每台服务器能升到 t 的机器各建一条任务，提交后经会话下发（only 非空时只看这几台机器）。
// t 是已归档的目标、manifestSHA 是它的清单摘要；调用方持着建任务的锁与 publication 读锁，并已核过 s.pdnd.origin。
// ctx 里已有事务时加入它（下发仍在最外层提交之后）。source 非空时记进审计：rollout 是收敛自动发的（rollout_dispatch.go）。
func (s *Service) createUpgrades(ctx context.Context, t PdndTarget, manifestSHA string, ids []uuid.UUID, only map[uuid.UUID]bool, source string) (UpgradeBatch, error) {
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
		byID := make(map[uuid.UUID]UpgradeServer, len(rows))
		for _, m := range rows {
			byID[m.ID] = m
		}
		latest, err := s.liveInstanceUpgrades(ctx, ids)
		if err != nil {
			return err
		}
		byServer := upgradesByServer(latest)
		sessions, err := s.checkedSessions(ctx, ids, latest)
		if err != nil {
			return err
		}
		streams := make(map[uuid.UUID]string)

		// candidate 是一台要建任务的机器；idx 是它的服务器在 results 里的位置
		type candidate struct {
			insert repo.ServerUpgradeInsert
			file   string
			idx    int
		}
		var candidates []candidate
		for i, id := range ids {
			m, ok := byID[id]
			if !ok {
				results[i].Reason = UpgradeBlockNotFound
				continue
			}
			plan, reason := serverUpgradePlan(t, m, sessions[id], openInstances(byServer[id]), only)
			if reason != "" {
				results[i].Reason = reason
				continue
			}
			for _, mu := range plan {
				streams[mu.Session.InstanceID] = mu.Session.SessionID
				candidates = append(candidates, candidate{
					insert: repo.ServerUpgradeInsert{
						ServerID:      id,
						InstanceID:    mu.Session.InstanceID,
						TargetVersion: t.Version,
						TargetSerial:  int64(t.Serial), //nolint:gosec // 读清单时已限定 serial ≤ MaxInt64（pdnd_manifest.go）
						TargetSHA256:  mu.Artifact.SHA256,
						FromVersion:   mu.Session.AgentVersion,
						FromSHA256:    mu.Session.BinarySHA256,
						CreatedBy:     createdBy,
						CreatedAt:     now,
						DeadlineAt:    now.Add(UpgradeDeadline),
					},
					file: mu.Artifact.File,
					idx:  i,
				})
			}
		}

		inserts := make([]repo.ServerUpgradeInsert, len(candidates))
		for i, c := range candidates {
			inserts[i] = c.insert
		}
		created, err := s.repo.InsertServerUpgrades(ctx, inserts)
		if err != nil {
			return err
		}

		// dispatch 是建上了任务的机器，按请求里服务器的先后
		type dispatch struct {
			serverID, instanceID, jobID uuid.UUID
			file                        string
			idx                         int
		}
		var sends []dispatch
		for _, c := range candidates {
			jobID, ok := created[c.insert.InstanceID]
			if !ok {
				// 同一台机器的另一次发起抢先建了任务
				continue
			}
			results[c.idx].OK = true
			sends = append(sends, dispatch{serverID: c.insert.ServerID, instanceID: c.insert.InstanceID, jobID: jobID, file: c.file, idx: c.idx})
		}
		var createdServers []string
		for i := range results {
			if results[i].OK {
				createdServers = append(createdServers, results[i].ServerID.String())
			} else if results[i].Reason == "" {
				results[i].Reason = UpgradeBlockInProgress
			}
		}
		instStr := make([]string, len(sends))
		for i, d := range sends {
			instStr[i] = d.instanceID.String()
		}
		data := map[string]any{
			"server_ids":      createdServers,
			"instance_ids":    instStr,
			"machine_filter":  len(only) > 0,
			"target_version":  t.Version,
			"manifest_sha256": manifestSHA,
			"target_serial":   t.Serial,
			"requested":       len(ids),
			"rejected":        len(ids) - len(createdServers),
		}
		if source != "" {
			data["source"] = source
		}
		if err := s.audit.Write(ctx, auditsvc.Event{Action: "server.upgrade_requested", ResourceType: "server_set", Data: data}); err != nil {
			return err
		}

		batch = UpgradeBatch{TargetVersion: t.Version, Results: results}
		if len(sends) == 0 {
			return nil
		}

		tx.AfterCommit(ctx, "node:upgrade_dispatch", func(ctx context.Context) {
			log := plog.From(ctx)
			base := s.pdndDownloadBase(ctx)
			sentAny := make(map[int]bool, len(ids))
			touched := make(map[uuid.UUID]bool, len(ids))
			for _, d := range sends {
				touched[d.serverID] = true
				cmd := UpgradeCommand{
					SessionID:        streams[d.instanceID],
					JobID:            d.jobID,
					Manifest:         t.Manifest,
					Signature:        t.Signature,
					BinaryURL:        base + "/pdnd/bin/" + d.file + "?manifest=" + manifestSHA,
					ConfirmWithinSec: UpgradeConfirmWithinSec,
				}
				fields := []zap.Field{zap.String("server_id", d.serverID.String()), zap.String("instance_id", d.instanceID.String()), zap.String("job_id", d.jobID.String())}
				if s.servers.SendUpgrade(d.serverID, d.instanceID, cmd) {
					sentAny[d.idx] = true
					if err := s.repo.MarkServerUpgradeSent(ctx, d.jobID, s.now()); err != nil {
						log.Warn("标记升级任务已下发失败", append(fields, zap.Error(err))...)
					}
					continue
				}
				reason := UpgradeBlockNotConnected
				if _, err := s.repo.FinishServerUpgrade(ctx, d.jobID, d.serverID, d.instanceID, []string{UpgradeSent}, UpgradeFailed, &reason, nil, s.now()); err != nil {
					log.Warn("下发失败时结束升级任务失败", append(fields, zap.Error(err))...)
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

func uniqueUUIDsInOrder(ids []uuid.UUID) []uuid.UUID {
	seen := make(map[uuid.UUID]bool, len(ids))
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// RecordUpgradeReport 按一台机器的回报对账它的升级任务（node 的会话层与 Hello 调；任务 id 对不上这台机器的不改）。原因码与详情由 node 规整过
// （cleanText 是节点自报文本唯一的规整入口），这里原样落库；原因码为空记 unknown。
// Staged：sent → staged；Failed、RolledBack：未结束、succeeded、timed_out → failed / rolled_back
// （新进程连上判了 succeeded 之后，助手仍可能确认超时去回退，回退失败报 FAILED；超时是面板猜测；都以节点回报为准）。
// 影响 0 行视为已处理；改到了推 nodes.changed。
func (s *Service) RecordUpgradeReport(ctx context.Context, serverID, instanceID uuid.UUID, r UpgradeReport, at time.Time) error {
	if r.JobID == uuid.Nil {
		return nil
	}
	reason := "unknown"
	if r.ReasonCode != "" {
		reason = r.ReasonCode
	}
	var detail *string
	if r.Detail != "" {
		d := r.Detail
		detail = &d
	}

	var changed bool
	var err error
	switch r.Phase {
	case UpgradePhaseStaged:
		changed, err = s.repo.StageServerUpgrade(ctx, r.JobID, serverID, instanceID, at)
	case UpgradePhaseFailed:
		changed, err = s.repo.FinishServerUpgrade(ctx, r.JobID, serverID, instanceID,
			[]string{UpgradeSent, UpgradeStaged, UpgradeSucceeded, UpgradeTimedOut}, UpgradeFailed, &reason, detail, at)
	case UpgradePhaseRolledBack:
		// 新进程已连上并判 succeeded 后，仍可能因未写 healthy 被助手装回旧版；以节点回报为准。
		changed, err = s.repo.FinishServerUpgrade(ctx, r.JobID, serverID, instanceID,
			[]string{UpgradeSent, UpgradeStaged, UpgradeSucceeded, UpgradeTimedOut}, UpgradeRolledBack, &reason, detail, at)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	if changed {
		s.servers.ServerChanged(ctx, serverID)
	}
	return nil
}

// SucceedUpgradeBySHA：这台机器新 Hello 自报的摘要等于它未结束任务（或它最近一次已超时的任务）的目标 = 升级成功。
// sha 是 node 规整过的 Hello 自报摘要（64 位小写 hex）。
func (s *Service) SucceedUpgradeBySHA(ctx context.Context, serverID, instanceID uuid.UUID, sha string, at time.Time) error {
	ok, err := s.repo.SucceedServerUpgradeBySHA(ctx, serverID, instanceID, sha, at)
	if err != nil {
		return err
	}
	if ok {
		s.servers.ServerChanged(ctx, serverID)
	}
	return nil
}

// WatchUpgrades 超时巡检（worker 任务 node:upgrade_watch 每分钟经 node 调）。
func (s *Service) WatchUpgrades(ctx context.Context) (int, error) {
	ids, err := s.repo.TimeoutServerUpgrades(ctx, s.now(), upgradeWatchBatch)
	if err != nil {
		return 0, err
	}
	seen := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		s.servers.ServerChanged(ctx, id)
	}
	return len(ids), nil
}

// pdndDownloadBase 是在线升级下发给节点的下载地址前缀，与一键安装同一个口径：设了通信域名就用它
// （域名分工后，官网域名上的 /pdnd/ 回 404），没设用配置的 public_base_url。
func (s *Service) pdndDownloadBase(ctx context.Context) string {
	if base := s.installBaseURL(ctx); base != "" {
		return base
	}
	return s.pdnd.origin
}

// installBaseURL 是 node 给的安装目标地址；端口没装配（只在测试里）时为空。
func (s *Service) installBaseURL(ctx context.Context) string {
	if s.servers == nil {
		return ""
	}
	return s.servers.InstallBaseURL(ctx)
}
