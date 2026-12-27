package service

// 节点端收敛（rollout）的接线：读写设置（fleet_rollout、fleet_rollout_excluded）、收集一拍的事实交给 planRollout（rollout_plan.go）、
// 每分钟一拍。mode = observe 只判定；mode = on 时按结论建任务、下发（rollout_dispatch.go）。规格见 .agents/rules/module-fleet.md「收敛」。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/fleet/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

const (
	// rolloutStartDelay：serve 起来后先等这么久再开始第一拍（节点在重连，会话事实还不全）
	rolloutStartDelay = 2 * time.Minute
	// rolloutInterval 是两拍的间隔
	rolloutInterval = time.Minute
	// rolloutMemBusyRatio：本进程 cgroup 的内存（不算能回收的文件缓存）用到上限的这个比例以上，这一拍不发
	rolloutMemBusyRatio = 0.6
	// rolloutLogServersMax 是日志里列出的「要发的服务器」个数上限
	rolloutLogServersMax = 20
	// rolloutReasonMaxChars 是暂不升原因的字数上限（库里 CHECK 同值）
	rolloutReasonMaxChars = 200
)

// RolloutPatch 里 Target 的两个取值。
const (
	RolloutTargetCurrent = "current" // 把面板现在托管的包定为目标
	RolloutTargetNone    = "none"    // 清空目标
)

// rolloutRuntime 是一拍用的可注入件与上一拍的摘要；零值即生产缺省，测试里直接改字段。
type rolloutRuntime struct {
	// memUsage 读本进程 cgroup 的内存用量与上限（读不出或没有上限时 ok 为假）；nil 用 cgroupMemory
	memUsage func() (current, limit uint64, ok bool)
	// startDelay、interval 是 RunRollout 的启动等待与节拍；零值用 rolloutStartDelay、rolloutInterval
	startDelay, interval time.Duration

	mu sync.Mutex
	// last 是上一拍结论的摘要，只有变了才记日志
	last string
}

// RolloutView 是收敛的设置与这一拍的结论（pandora fleet rollout）。
type RolloutView struct {
	Config RolloutConfig
	Plan   RolloutPlan
}

// RolloutPatch 是对收敛设置的一次修改：nil 的不动。
type RolloutPatch struct {
	Mode   *string
	Follow *bool
	// Pilots 整份替换试点名单（给空名单即清空）
	Pilots *[]uuid.UUID
	// Target 是 RolloutTargetCurrent 或 RolloutTargetNone
	Target *string
}

// loadRolloutConfig 读设置与暂不升名单；forUpdate 为真时锁住设置那一行（在事务里用）。
func (s *Service) loadRolloutConfig(ctx context.Context, forUpdate bool) (RolloutConfig, error) {
	row, err := s.repo.LoadRollout(ctx, forUpdate)
	if err != nil {
		return RolloutConfig{}, err
	}
	excluded, err := s.repo.ListRolloutExcluded(ctx)
	if err != nil {
		return RolloutConfig{}, err
	}
	cfg := RolloutConfig{
		Mode: row.Mode, Follow: row.Follow, Pilots: row.Pilots, UpdatedAt: row.UpdatedAt,
		Excluded: make(map[uuid.UUID]string, len(excluded)),
	}
	for _, e := range excluded {
		cfg.Excluded[e.ServerID] = e.Reason
	}
	// 四列同空同有（库里 fleet_rollout_target_shape）
	if row.TargetManifestSHA != nil && row.TargetVersion != nil && row.TargetSerial != nil && row.TargetSince != nil {
		cfg.TargetManifestSHA, cfg.TargetVersion, cfg.TargetSince = *row.TargetManifestSHA, *row.TargetVersion, *row.TargetSince
		cfg.TargetSerial = uint64(*row.TargetSerial) //nolint:gosec // 库里 CHECK (target_serial > 0)
	}
	return cfg, nil
}

// RolloutStatus 收集这一拍的事实、算出结论，连同设置一起返回。只读，不建任务、不下发。
func (s *Service) RolloutStatus(ctx context.Context) (RolloutView, error) {
	cfg, err := s.loadRolloutConfig(ctx, false)
	if err != nil {
		return RolloutView{}, err
	}
	plan, err := s.rolloutPlan(ctx, cfg)
	if err != nil {
		return RolloutView{}, err
	}
	return RolloutView{Config: cfg, Plan: plan}, nil
}

// rolloutPlan 按设置收集事实并调 planRollout。
func (s *Service) rolloutPlan(ctx context.Context, cfg RolloutConfig) (RolloutPlan, error) {
	in, err := s.rolloutFacts(ctx, cfg)
	if err != nil {
		return RolloutPlan{}, err
	}
	return planRollout(in), nil
}

// rolloutFacts 按设置收集一拍的事实。关着或没有目标时不读任何事实（结论是 idle）。
func (s *Service) rolloutFacts(ctx context.Context, cfg RolloutConfig) (rolloutInput, error) {
	in := rolloutInput{Now: s.now(), Config: cfg}
	if (cfg.Mode != RolloutObserve && cfg.Mode != RolloutOn) || cfg.TargetManifestSHA == "" {
		return in, nil
	}
	in.Target = s.archivedTarget(ctx, cfg.TargetManifestSHA)
	in.MemBusy = s.rolloutMemBusy()

	instances, err := s.servers.RolloutInstances(ctx)
	if err != nil {
		return rolloutInput{}, err
	}
	serverIDs := make([]uuid.UUID, 0, len(instances))
	for _, m := range instances {
		serverIDs = append(serverIDs, m.ServerID)
	}
	serverIDs = uniqueUUIDsInOrder(serverIDs)
	// 自检（SessionUpgradeInfo.check）要对着每台机器最近一次任务算，口径同后台列表
	latest, err := s.liveInstanceUpgrades(ctx, serverIDs)
	if err != nil {
		return rolloutInput{}, err
	}
	checked, err := s.checkedSessions(ctx, serverIDs, latest)
	if err != nil {
		return rolloutInput{}, err
	}
	sessions := make(map[uuid.UUID]SessionUpgradeInfo)
	for _, list := range checked {
		for _, si := range list {
			sessions[si.InstanceID] = si
		}
	}
	jobs, err := s.repo.RolloutJobs(ctx, int64(cfg.TargetSerial), cfg.TargetSince) //nolint:gosec // 来自库里的 bigint
	if err != nil {
		return rolloutInput{}, err
	}

	in.Machines = make([]rolloutMachine, 0, len(instances))
	for _, m := range instances {
		rm := rolloutMachine{
			ServerID: m.ServerID, InstanceID: m.InstanceID, ServerName: m.ServerName,
			Ready: m.Ready, LastSeen: m.LastSeen, FailedNodes: m.FailedNodes,
		}
		rm.Session, rm.Online = sessions[m.InstanceID]
		for i, j := range jobs[m.InstanceID] {
			if j.Kind == "revert" {
				// 新的在前。只有它是这台对这个目标最新的一条任务时才算数：退回之后又被升上来的，以后来那次升级为准
				if i == 0 {
					rm.RevertStatus = j.Status
				}
				continue
			}
			rm.Jobs = append(rm.Jobs, rolloutJob{Status: j.Status, ReasonCode: j.ReasonCode, FinishedAt: j.FinishedAt})
		}
		in.Machines = append(in.Machines, rm)
	}
	return in, nil
}

// UpdateRollout 改收敛的设置，每次修改写一条审计。
func (s *Service) UpdateRollout(ctx context.Context, p RolloutPatch) error {
	fields := map[string]string{}
	if p.Mode == nil && p.Follow == nil && p.Pilots == nil && p.Target == nil {
		fields["rollout"] = "至少给一项要改的设置"
	}
	if p.Mode != nil {
		switch *p.Mode {
		case RolloutOff, RolloutObserve, RolloutOn:
		default:
			fields["mode"] = "只能是 off、observe 或 on"
		}
	}
	if p.Target != nil && *p.Target != RolloutTargetCurrent && *p.Target != RolloutTargetNone {
		fields["target"] = "只能是 current 或 none"
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	if p.Pilots != nil {
		pilots := uniqueUUIDsInOrder(*p.Pilots)
		known, err := s.servers.UpgradeServers(ctx, pilots)
		if err != nil {
			return err
		}
		if len(known) != len(pilots) {
			return errs.Invalid(map[string]string{"pilots": "试点里有不存在的服务器"})
		}
		p.Pilots = &pilots
	}
	return s.changeRollout(ctx, p, false)
}

// changeRollout 落一次设置修改（入参已校验）。follow 为真时是一拍里的自动跟随：锁住行后再核一遍「没关总开关、仍在跟随、新包的序号更高」，
// 不成立就什么都不改（期间有人关了总开关、关了跟随或另定了目标）。
// 把面板托管的包定为目标时，从读包、归档到设置落库全程持 publication 读锁（同 RequestUpgrades）：
// 撤回插不进「归档完」与「写进设置」之间（守卫 TestRolloutTargetWriteExcludesWithdraw）。
func (s *Service) changeRollout(ctx context.Context, p RolloutPatch, follow bool) error {
	patch := repo.RolloutPatch{Mode: p.Mode, Follow: p.Follow, Pilots: p.Pilots}
	data := map[string]any{}
	if follow {
		data["source"] = "follow"
	}
	if p.Mode != nil {
		data["mode"] = *p.Mode
	}
	if p.Follow != nil {
		data["follow"] = *p.Follow
	}
	if p.Pilots != nil {
		data["pilots"] = len(*p.Pilots)
	}
	if p.Target != nil {
		patch.Target = &repo.RolloutTarget{}
		data["target"] = RolloutTargetNone
		if *p.Target == RolloutTargetCurrent {
			s.publication.RLock()
			defer s.publication.RUnlock()
			target, err := s.pinCurrentTarget(ctx)
			if err != nil {
				return err
			}
			patch.Target = &target
			data["target"], data["target_version"] = RolloutTargetCurrent, target.Version
			data["target_serial"], data["manifest_sha256"] = target.Serial, target.ManifestSHA
		}
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		cfg, err := s.loadRolloutConfig(ctx, true)
		if err != nil {
			return err
		}
		if follow && (cfg.Mode == RolloutOff || !cfg.Follow || patch.Target == nil ||
			(cfg.TargetManifestSHA != "" && uint64(patch.Target.Serial) <= cfg.TargetSerial)) { //nolint:gosec // 清单的 serial 在 1..MaxInt64
			return nil
		}
		if !follow && patch.Target != nil {
			if err := s.refuseRetargetWhenHalted(ctx, cfg, patch.Target.ManifestSHA); err != nil {
				return err
			}
		}
		if err := s.repo.UpdateRollout(ctx, patch, s.now()); err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: "server.rollout_changed", ResourceType: "server_set", Data: data})
	})
}

// refuseRetargetWhenHalted 挡住人工改目标时把停发的证据清零：证据只算 target_since 之后的任务，
// 重新指定同一个包会刷新它，清空目标后再指定（或由自动跟随重新定上）也一样，等于绕过停发。
// 停发的人工放行口只有 exclude（xiaobai 12-19）；换成另一个包不拦。总开关关着时按开着判，关了再指定也拦。
// 按证据判、不按结论判：目标的归档一时读不出时结论是 blocked 而不是 halted，证据还在就照样拦
// （12-19 审查：否则趁归档读不出清空目标，归档恢复后自动跟随把同一个包重新定上，证据就没了）。
// 调用方已锁住设置行；next 是要写进去的清单摘要，清空目标时为空。
func (s *Service) refuseRetargetWhenHalted(ctx context.Context, cfg RolloutConfig, next string) error {
	if cfg.TargetManifestSHA == "" || (next != "" && next != cfg.TargetManifestSHA) {
		return nil
	}
	if cfg.Mode == RolloutOff {
		cfg.Mode = RolloutObserve
	}
	plan, err := s.rolloutPlan(ctx, cfg)
	if err != nil {
		return err
	}
	if !rolloutHaltEvidence(len(plan.Faulty()), plan.Soaked) {
		return nil
	}
	return errs.Newf(errs.Conflict, "这个目标有故障证据、停发着，重新指定或清空它会把证据清零，等于绕过停发；"+
		"查明是哪台机器自己的事就 exclude 它，不想再发用 set --mode off 或 withdraw 这个版本")
}

// pinCurrentTarget 把面板现在托管的包归档（pin），返回要写进设置的目标。调用方持着 publication 读锁，
// 并一直持到设置落库（见 changeRollout）。
func (s *Service) pinCurrentTarget(ctx context.Context) (repo.RolloutTarget, error) {
	if s.pdnd.dir == "" {
		return repo.RolloutTarget{}, errs.Wrap(errs.Unavailable, errors.New("节点端安装分发没有装配（UsePdndDist）"))
	}
	t := s.PdndTarget(ctx)
	if !t.Available {
		return repo.RolloutTarget{}, errs.Newf(errs.Conflict, "现在不能把面板托管的节点包定为目标："+pdndTargetReasonText(t.Reason))
	}
	manifestSHA, err := s.pin(ctx, t)
	if err != nil {
		return repo.RolloutTarget{}, errs.Wrap(errs.Unavailable, err)
	}
	return repo.RolloutTarget{
		ManifestSHA: manifestSHA, Version: t.Version, Since: s.now(),
		Serial: int64(t.Serial), //nolint:gosec // 读清单时已限定 serial ≤ MaxInt64（pdnd_manifest.go）
	}, nil
}

// ExcludeRollout 把一台服务器加进暂不升名单（已在名单里就更新原因），写审计。
func (s *Service) ExcludeRollout(ctx context.Context, serverID uuid.UUID, reason string) error {
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n == 0 || n > rolloutReasonMaxChars {
		return errs.Invalid(map[string]string{"reason": "原因要写，1 到 200 字"})
	}
	known, err := s.servers.UpgradeServers(ctx, []uuid.UUID{serverID})
	if err != nil {
		return err
	}
	if len(known) == 0 {
		return errs.Newf(errs.NotFound, "没有找到这台服务器")
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.UpsertRolloutExcluded(ctx, serverID, reason, s.now()); err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action: "server.rollout_changed", ResourceType: "server", ResourceID: &serverID,
			Data: map[string]any{"excluded": true, "reason": reason},
		})
	})
}

// IncludeRollout 把一台服务器移出暂不升名单，写审计；本来就不在名单里时什么都不做（重复执行不报错）。
func (s *Service) IncludeRollout(ctx context.Context, serverID uuid.UUID) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		removed, err := s.repo.DeleteRolloutExcluded(ctx, serverID)
		if err != nil || !removed {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action: "server.rollout_changed", ResourceType: "server", ResourceID: &serverID,
			Data: map[string]any{"excluded": false},
		})
	})
}

// RolloutTick 是收敛的一拍：跟随打开时把面板带来的序号更高的包定为目标，然后算结论；结论的摘要与上一拍不同才记一行日志；
// mode = on 时按结论建任务、下发（actRollout）。跟随失败不挡这一拍的判定与下发，错误在最后一起返回。
func (s *Service) RolloutTick(ctx context.Context) error {
	followErr := s.followRollout(ctx)
	view, err := s.RolloutStatus(ctx)
	if err != nil {
		return err
	}
	s.logRollout(ctx, view)
	return errors.Join(followErr, s.actRollout(ctx, view))
}

// followRollout：跟随打开、面板现在托管的包可用、它的序号比当前目标高（或还没有目标）时，把它定为目标。
// 总开关关着（off）时不跟：off 是什么都不动，重新打开后的第一拍再跟上。
func (s *Service) followRollout(ctx context.Context) error {
	cfg, err := s.loadRolloutConfig(ctx, false)
	if err != nil || !cfg.Follow || cfg.Mode == RolloutOff {
		return err
	}
	// 先不持锁看一眼：绝大多数拍没有新包，不去抢建任务的锁、不归档
	if t := s.PdndTarget(ctx); !t.Available || (cfg.TargetManifestSHA != "" && t.Serial <= cfg.TargetSerial) {
		return nil
	}
	current := RolloutTargetCurrent
	return s.changeRollout(ctx, RolloutPatch{Target: &current}, true)
}

// logRollout 在结论的摘要（状态、原因、各计数、要发的机器集合）与上一拍不同时记一行 Info；
// 开着下发时停发（halted）记 Error：有证据指向这个版本有问题，要开发来看（报错分组见 error 就开线程）。
func (s *Service) logRollout(ctx context.Context, v RolloutView) {
	p := v.Plan
	sends := p.Sends()
	instances := make([]string, len(sends))
	var servers []string
	seen := make(map[uuid.UUID]bool, len(sends))
	for i, m := range sends {
		instances[i] = m.InstanceID.String()
		if !seen[m.ServerID] && len(servers) < rolloutLogServersMax {
			seen[m.ServerID] = true
			servers = append(servers, m.ServerID.String())
		}
	}
	sort.Strings(instances)
	attention, faulty := len(p.Attention()), len(p.Faulty())
	digest := fmt.Sprintf("%s|%s|%s|%s|%d|%d|%d|%d|%d|%d|%d|%s", v.Config.Mode, v.Config.TargetManifestSHA, p.State, p.Reason,
		p.Total, p.OnTarget, p.Soaked, p.Open, p.Limit, attention, faulty, strings.Join(instances, ","))
	s.rollout.mu.Lock()
	changed := s.rollout.last != digest
	s.rollout.last = digest
	s.rollout.mu.Unlock()
	if !changed {
		return
	}
	fields := []zap.Field{
		zap.String("mode", v.Config.Mode), zap.String("state", p.State), zap.String("reason", p.Reason),
		zap.String("target_version", v.Config.TargetVersion),
		zap.Int("total", p.Total), zap.Int("on_target", p.OnTarget), zap.Int("soaked", p.Soaked), zap.Int("open", p.Open),
		zap.Int("limit", p.Limit), zap.Int("attention", attention), zap.Int("faulty", faulty),
		zap.Int("send", len(sends)), zap.Strings("send_server_ids", servers),
	}
	if v.Config.Mode == RolloutOn && p.State == RolloutHalted {
		plog.From(ctx).Error("节点收敛停发", fields...)
		return
	}
	plog.From(ctx).Info("节点收敛", fields...)
}

// RunRollout 在 serve 里跑收敛：启动后先等一会儿（节点在重连），之后每分钟一拍，出错记 Warn 接着跑；ctx 结束就返回。
func (s *Service) RunRollout(ctx context.Context) {
	delay, every := s.rollout.startDelay, s.rollout.interval
	if delay <= 0 {
		delay = rolloutStartDelay
	}
	if every <= 0 {
		every = rolloutInterval
	}
	start := time.NewTimer(delay)
	defer start.Stop()
	select {
	case <-ctx.Done():
		return
	case <-start.C:
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := s.RolloutTick(ctx); err != nil && ctx.Err() == nil {
			plog.From(ctx).Warn("节点收敛这一拍失败", zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// rolloutMemBusy：面板进程的内存（不算能回收的文件缓存）用到上限的 60% 以上；读不出或没有上限为假。
func (s *Service) rolloutMemBusy() bool {
	read := s.rollout.memUsage
	if read == nil {
		read = cgroupMemory
	}
	current, limit, ok := read()
	return ok && limit > 0 && float64(current) >= rolloutMemBusyRatio*float64(limit)
}

// cgroupMemory 读本进程 cgroup v2 的内存用量（不算能回收的文件缓存）与上限。
func cgroupMemory() (current, limit uint64, ok bool) {
	return readCgroupMemory("/proc/self/cgroup", "/sys/fs/cgroup")
}

// readCgroupMemory 从 procCgroup 的 `0::<路径>` 行拼出 sysRoot 下的 cgroup 目录，读 memory.current、memory.max 与 memory.stat；
// 没有 v2 的行、文件读不出、上限是 max（没有上限）时 ok 为假。
func readCgroupMemory(procCgroup, sysRoot string) (current, limit uint64, ok bool) {
	raw, err := os.ReadFile(procCgroup) //nolint:gosec // 路径是常量，只有测试换成临时文件
	if err != nil {
		return 0, 0, false
	}
	dir := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if path, found := strings.CutPrefix(strings.TrimSpace(line), "0::"); found {
			dir = filepath.Join(sysRoot, path)
			break
		}
	}
	if dir == "" {
		return 0, 0, false
	}
	read := func(name string) (uint64, bool) {
		b, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // 目录来自内核给的 cgroup 路径
		if err != nil {
			return 0, false
		}
		n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		return n, err == nil
	}
	if current, ok = read("memory.current"); !ok {
		return 0, 0, false
	}
	// memory.max 是 "max" 时解析失败，即没有上限
	if limit, ok = read("memory.max"); !ok {
		return 0, 0, false
	}
	// 能回收的文件缓存不算占用：memory.current 连页缓存一起算，而面板给节点发升级包时读的包文件、
	// 自己写的日志都记在本 cgroup 的页缓存里，内存紧时由内核回收，不会让进程被 OOM 杀掉。
	// 算进去的话，放量到一半会被自己读出来的缓存挡住，而且没有重启就不会降下来
	// （12-20 生产：匿名内存是上限的 47%，连缓存 66%，放量停了一个多小时）。读不出 memory.stat 时不减。
	if cache := cgroupFileCache(filepath.Join(dir, "memory.stat")); cache < current {
		current -= cache
	} else {
		// 两个文件不是同一刻读的
		current = 0
	}
	return current, limit, true
}

// cgroupFileCache 从 memory.stat 取能回收的文件缓存（inactive_file + active_file；shmem 在匿名页的
// 两项里，不在这里）。读不出按 0。
func cgroupFileCache(path string) uint64 {
	raw, err := os.ReadFile(path) //nolint:gosec // 目录来自内核给的 cgroup 路径
	if err != nil {
		return 0
	}
	var cache uint64
	for _, line := range strings.Split(string(raw), "\n") {
		name, value, found := strings.Cut(line, " ")
		if !found || (name != "inactive_file" && name != "active_file") {
			continue
		}
		if n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64); err == nil {
			cache += n
		}
	}
	return cache
}
