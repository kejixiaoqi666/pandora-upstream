package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// workRecord 是 WorkDir/applying：助手进行中的那一次升级，被打断后据此续做。只在 root 的 0700 工作区里，可信。
type workRecord struct {
	JobID            string `json:"job_id"`
	TargetSHA256     string `json:"target_sha256"`
	PrevSHA256       string `json:"prev_sha256"`
	ConfirmWithinSec uint32 `json:"confirm_within_sec"`
	StartedAt        int64  `json:"started_at"` // Unix 秒；确认时限从这里算
	Stage            string `json:"stage"`      // stageInstalling / stageInstalled / stageRollingBack
	Resumed          bool   `json:"resumed"`    // 已经续做过一次确认：再被打断就不再给新的确认窗口
	// Revert 为真表示这一次是「装回上一版」：Target 是原来的 .prev，Prev 是退回前装着的版本（此时已拷成 .prev）。
	// 成功时据此写工作区 reverted；确认、续做、回退的走法与升级完全相同。
	Revert bool `json:"revert,omitempty"`
	// 可选 V6 rn_server_bin 伴生工件状态：为空表示本次升级不涉及 V6 内核。
	V6TargetSHA256 string `json:"v6_target_sha256,omitempty"`
	V6PrevSHA256   string `json:"v6_prev_sha256,omitempty"`
	V6PrevExisted  bool   `json:"v6_prev_existed,omitempty"`
	// 进入回退时记下要写的结局，续做回退时照用。
	ResultPhase  string `json:"result_phase,omitempty"`
	ResultCode   string `json:"result_code,omitempty"`
	ResultDetail string `json:"result_detail,omitempty"`
}

const (
	stageInstalling  = "installing"
	stageInstalled   = "installed"
	stageRollingBack = "rolling_back"
)

// Helper 是 root 侧升级助手：从 pandora 暂存目录取件、验签、替换二进制并确认或回退。
type Helper struct {
	StateParent  string // DefaultStateParent；StateDir = StateParent/StateSubdir
	WorkDir      string // DefaultWorkDir
	BinPath      string // DefaultBinPath；.prev / .new 在同目录
	V6BinPath    string // 可选覆盖 V6 rn_server_bin 路径；空时生产取 DefaultV6BinPath
	Keyring      *Keyring
	BuildSerial  uint64
	GOARCH       string
	Service      ServiceManager
	Unit         string                                           // 空即 MainUnit
	Now          func() time.Time                                 // nil 即 time.Now
	Sleep        func(ctx context.Context, d time.Duration) error // nil 即真睡
	PollInterval time.Duration                                    // 0 即 1 秒
	Log          *slog.Logger
}

// Run 执行一次升级助手主流程：处理新 request 或续做工作区里的 applying。
func (h *Helper) Run(ctx context.Context) error {
	if err := ensureWorkDir(h.workDir()); err != nil {
		return err
	}

	applyingPath := h.workApplyingPath()
	if _, err := os.Lstat(applyingPath); err == nil {
		rec, err := h.loadRecord()
		if err != nil {
			h.log().Error("工作区 applying 解析失败，清空工作区", "err", err)
			h.removeWorkArtifacts()
			return nil
		}
		return h.resume(ctx, rec)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	h.settleKeep()
	h.settleV6Keep()

	state, err := openStateDir(h.stateParent())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer state.Close()

	if _, err := state.Lstat(FileRequest); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	return h.take(ctx, state)
}

func (h *Helper) stateParent() string {
	if h.StateParent != "" {
		return h.StateParent
	}
	return DefaultStateParent
}

func (h *Helper) workDir() string {
	if h.WorkDir != "" {
		return h.WorkDir
	}
	return DefaultWorkDir
}

func (h *Helper) binPath() string {
	if h.BinPath != "" {
		return h.BinPath
	}
	return DefaultBinPath
}

func (h *Helper) unit() string {
	if h.Unit != "" {
		return h.Unit
	}
	return MainUnit
}

func (h *Helper) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Helper) sleep() func(context.Context, time.Duration) error {
	if h.Sleep != nil {
		return h.Sleep
	}
	return func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
}

func (h *Helper) poll() time.Duration {
	if h.PollInterval > 0 {
		return h.PollInterval
	}
	return time.Second
}

func (h *Helper) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

func (h *Helper) prevPath() string { return h.binPath() + ".prev" }
func (h *Helper) keepPath() string { return h.prevPath() + ".keep" }
func (h *Helper) newPath() string  { return h.binPath() + ".new" }

func (h *Helper) workApplyingPath() string {
	return filepath.Join(h.workDir(), FileApplying)
}

func (h *Helper) workFile(name string) string {
	return filepath.Join(h.workDir(), name)
}

func (h *Helper) saveRecord(rec workRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeFileSync(h.workApplyingPath(), data, 0o600)
}

func (h *Helper) loadRecord() (workRecord, error) {
	data, err := os.ReadFile(h.workApplyingPath())
	if err != nil {
		return workRecord{}, err
	}
	var rec workRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return workRecord{}, err
	}
	return rec, nil
}

// removeWorkArtifacts 清空工作区，只留 reverted：它不属于哪一次任务，
// 坏的 request 或 applying 不该顺手把「不许来回翻」的记录也清掉。
func (h *Helper) removeWorkArtifacts() {
	entries, err := os.ReadDir(h.workDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == FileReverted {
			continue
		}
		_ = os.RemoveAll(filepath.Join(h.workDir(), e.Name()))
	}
}

func (h *Helper) take(ctx context.Context, state *os.Root) error {
	wd := h.workDir()
	copyErrs := make(map[string]error)
	for _, name := range []string{FileRequest, FileNext, FileV6Next, FileManifest, FileSignature} {
		dst := filepath.Join(wd, name)
		var max int64
		switch name {
		case FileRequest:
			max = MaxSmallFileBytes
		case FileNext, FileV6Next:
			max = MaxBinaryBytes
		case FileManifest:
			max = MaxManifestBytes
		case FileSignature:
			max = MaxSignatureBytes
		}
		if err := copyFromState(state, name, dst, max); err != nil {
			copyErrs[name] = err
		}
	}
	for _, name := range []string{FileNext, FileV6Next, FileManifest, FileSignature} {
		_ = removeState(state, name)
	}
	// request 删不掉（被换成非空目录等）时 path 单元会立即再触发：报错退出，让 journal 与单元状态看得出来
	if err := removeState(state, FileRequest); err != nil {
		h.log().Error("删除暂存 request 失败", "err", err)
		h.removeWorkArtifacts()
		return fmt.Errorf("删除暂存 request: %w", err)
	}

	reqData, err := os.ReadFile(h.workFile(FileRequest))
	if err != nil || copyErrs[FileRequest] != nil {
		if copyErrs[FileRequest] != nil {
			h.log().Warn("request 暂存不可用", "err", copyErrs[FileRequest])
		} else {
			h.log().Warn("request 读取失败", "err", err)
		}
		h.removeWorkArtifacts()
		return nil
	}
	var req Request
	if err := json.Unmarshal(reqData, &req); err != nil || !ValidJobID(req.JobID) {
		h.log().Warn("request JSON 无效或 job_id 不合规")
		h.removeWorkArtifacts()
		return nil
	}

	if req.Revert {
		// 退回不用暂存件：缺了或拷不出来都不算错，拷进来的也不留在工作区
		for _, name := range []string{FileNext, FileV6Next, FileManifest, FileSignature} {
			_ = os.Remove(h.workFile(name))
		}
		return h.revert(ctx, state, req)
	}

	for _, name := range []string{FileNext, FileManifest, FileSignature} {
		if copyErrs[name] != nil {
			h.finish(state, nil, &Result{
				JobID:      req.JobID,
				Phase:      PhaseFailed,
				ReasonCode: ReasonApplyFailed,
				Detail:     fmt.Sprintf("暂存文件不可用：%v", copyErrs[name]),
			})
			return nil
		}
	}

	manifest, err := os.ReadFile(h.workFile(FileManifest))
	if err != nil {
		h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonApplyFailed, Detail: "暂存文件不可用：" + err.Error()})
		return nil
	}
	sig, err := os.ReadFile(h.workFile(FileSignature))
	if err != nil {
		h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonApplyFailed, Detail: "暂存文件不可用：" + err.Error()})
		return nil
	}

	_, art, err := Check(h.Keyring, manifest, sig, h.BuildSerial, h.GOARCH)
	if err != nil {
		code, detail := ReasonOf(err, ReasonManifestInvalid)
		h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: code, Detail: detail})
		return nil
	}

	nextSum, err := sha256File(h.workFile(FileNext))
	if err != nil {
		h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonApplyFailed, Detail: "暂存文件不可用：" + err.Error()})
		return nil
	}
	if nextSum != art.SHA256 {
		h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonSHA256Mismatch, Detail: "二进制摘要与清单不符"})
		return nil
	}
	if art.V6Core != nil {
		if copyErrs[FileV6Next] != nil {
			h.finish(state, nil, &Result{
				JobID:      req.JobID,
				Phase:      PhaseFailed,
				ReasonCode: ReasonApplyFailed,
				Detail:     fmt.Sprintf("V6 内核暂存文件不可用：%v", copyErrs[FileV6Next]),
			})
			return nil
		}
		v6Sum, err := sha256File(h.workFile(FileV6Next))
		if err != nil {
			h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonApplyFailed, Detail: "V6 内核暂存文件不可用：" + err.Error()})
			return nil
		}
		if v6Sum != art.V6Core.SHA256 {
			h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonSHA256Mismatch, Detail: "V6 内核摘要与清单不符"})
			return nil
		}
	}

	// 只在两次校验均通过后迁移；失败不动二进制、.prev 或运行中的服务。
	if svc, ok := h.Service.(interface {
		PrepareReload(context.Context, string) error
	}); ok {
		if err := svc.PrepareReload(ctx, h.unit()); err != nil {
			h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonApplyFailed, Detail: err.Error()})
			return nil
		}
	}
	return h.install(ctx, state, req, art)
}

func (h *Helper) install(ctx context.Context, state *os.Root, req Request, art Artifact) error {
	prev, err := sha256File(h.binPath())
	if err != nil {
		h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonApplyFailed, Detail: "读不到现有二进制"})
		return nil
	}
	rec := workRecord{
		JobID:            req.JobID,
		TargetSHA256:     art.SHA256,
		PrevSHA256:       prev,
		ConfirmWithinSec: req.ConfirmWithinSec,
		StartedAt:        h.now().Unix(),
		Stage:            stageInstalling,
	}
	// 下面的失败都带 rec 交给 finish：二进制还是换装前那一版时，它把更早的 .prev 放回去（restorePrev）
	fail := func(err error) error {
		_ = os.Remove(h.newPath())
		h.finish(state, &rec, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonApplyFailed, Detail: err.Error()})
		return nil
	}
	// 更早的 .prev 先留一个硬链接 .prev.keep：这次没装成时 finish 把它放回去。留不下只少一份退回副本，不挡升级。
	_ = os.Remove(h.keepPath())
	if err := os.Link(h.prevPath(), h.keepPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.log().Warn("保留上一版副本失败，这次没装成时不放回", "job_id", req.JobID, "err", err)
	}
	if err := copyFileSync(h.binPath(), h.prevPath(), 0o755); err != nil {
		return fail(err)
	}
	if err := copyFileSync(h.workFile(FileNext), h.newPath(), 0o755); err != nil {
		return fail(err)
	}
	if art.V6Core != nil {
		if err := h.prepareV6Install(&rec, art.V6Core); err != nil {
			return fail(err)
		}
	}
	if err := h.saveRecord(rec); err != nil {
		return fail(err)
	}
	if err := renameSync(h.newPath(), h.binPath()); err != nil {
		return fail(err)
	}
	if art.V6Core != nil {
		if err := renameSync(h.v6NewPath(), h.v6BinPath()); err != nil {
			return h.rollbackWith(ctx, state, rec, PhaseFailed, ReasonApplyFailed, fmt.Sprintf("替换 V6 内核失败：%v", err), false)
		}
	}

	rec.Stage = stageInstalled
	rec.StartedAt = h.now().Unix()
	if err := h.saveRecord(rec); err != nil {
		h.log().Warn("更新工作区 applying 失败", "job_id", req.JobID, "err", err)
	}
	return h.confirm(ctx, state, rec, false)
}

// confirm 写好确认标记后重启并等 healthy。running 表示新版可能已在运行（续做时），
// 写不了标记要回退时据此决定装回旧版后要不要重启。
func (h *Helper) confirm(ctx context.Context, state *os.Root, rec workRecord, running bool) error {
	// 新进程只认暂存 applying 才会写 healthy：写不了就必然超时回退，而面板已在新 Hello 上记成功。所以不重启，直接装回旧版。
	if err := h.prepareMarker(state, rec); err != nil {
		return h.rollbackWith(ctx, state, rec, PhaseFailed, ReasonApplyFailed, fmt.Sprintf("写不了确认标记：%v", err), running)
	}

	var hot bool
	if svc, ok := h.Service.(interface {
		Reload(context.Context, string) (bool, error)
	}); ok {
		_ = removeState(state, FileHandoverError) // 别的 reload 留下的不算这一次
		var err error
		hot, err = svc.Reload(ctx, h.unit())
		if err != nil {
			return h.rollbackWith(ctx, state, rec, PhaseFailed, ReasonApplyFailed, handoverDetail(state, err), running)
		}
	}
	if !hot {
		if err := h.Service.Restart(ctx, h.unit()); err != nil {
			return h.rollback(ctx, state, rec, PhaseFailed, ReasonApplyFailed, fmt.Sprintf("重启失败：%v", err))
		}
	}

	deadline := time.Unix(rec.StartedAt, 0).Add(ClampConfirm(rec.ConfirmWithinSec))
	for {
		if h.healthyOK(state, rec) {
			return h.success(state, rec)
		}
		if !h.now().Before(deadline) {
			break
		}
		if err := h.sleep()(ctx, h.poll()); err != nil {
			return err
		}
	}
	sec := int(ClampConfirm(rec.ConfirmWithinSec).Seconds())
	return h.rollback(ctx, state, rec, PhaseRolledBack, ReasonConfirmTimeout,
		fmt.Sprintf("新进程 %d 秒内没连上面板，已装回旧版", sec))
}

// handoverDetail：reload 失败时 systemctl 只说控制进程退出了，交接为什么没成（卡在哪一步）由节点进程写在
// FileHandoverError 里，读到就放在详情前面（面板截断时先截掉后面的 systemctl 输出）。
func handoverDetail(state *os.Root, err error) string {
	if state == nil {
		return err.Error()
	}
	raw, rerr := readState(state, FileHandoverError, MaxHandoverErrorBytes)
	_ = removeState(state, FileHandoverError)
	if rerr != nil || len(bytes.TrimSpace(raw)) == 0 {
		return err.Error()
	}
	return fmt.Sprintf("热交接没成：%s；%v", strings.ToValidUTF8(string(bytes.TrimSpace(raw)), "?"), err)
}

// prepareMarker 写暂存 applying 并删掉旧的 healthy；暂存目录打不开时同样算失败。
func (h *Helper) prepareMarker(state *os.Root, rec workRecord) error {
	if state == nil {
		return errors.New("暂存目录不可用")
	}
	marker, err := json.Marshal(Marker{JobID: rec.JobID, SHA256: rec.TargetSHA256})
	if err != nil {
		return err
	}
	if err := writeState(state, FileApplying, marker); err != nil {
		return err
	}
	return removeState(state, FileHealthy)
}

func (h *Helper) healthyOK(state *os.Root, rec workRecord) bool {
	if state == nil {
		return false
	}
	raw, err := readState(state, FileHealthy, MaxSmallFileBytes)
	if err != nil {
		return false
	}
	var m Marker
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	return m.JobID == rec.JobID && m.SHA256 == rec.TargetSHA256
}

func (h *Helper) success(state *os.Root, rec workRecord) error {
	if rec.Revert {
		// 记录在退回动文件之前已写好（helper_revert.go）；这里再写一次只为补上旧版助手开头没写的情形，失败不影响结局
		if err := h.recordReverted(rec.PrevSHA256); err != nil {
			h.log().Warn("补写工作区 reverted 失败", "job_id", rec.JobID, "err", err)
		}
		h.log().Info("退回上一版成功", "job_id", rec.JobID)
	} else {
		// 正常升级成功后 .prev 是这次升级之前的版本，「刚退回又翻回去」已无从谈起：清掉记录，免得以后退回到同一摘要的版本被误拒
		// （B 退回 A、再升 A→B→C 后，C 退回 B 是合法的）
		if err := os.Remove(h.workFile(FileReverted)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			h.log().Warn("清掉退回记录失败", "job_id", rec.JobID, "err", err)
		}
		h.log().Info("升级成功", "job_id", rec.JobID)
	}
	h.finish(state, &rec, nil)
	return nil
}

func (h *Helper) rollback(ctx context.Context, state *os.Root, rec workRecord, phase, code, detail string) error {
	return h.rollbackWith(ctx, state, rec, phase, code, detail, true)
}

// rollbackWith：restart 为 false 时只装回 .prev、不重启（新版还没被重启拉起，跑着的仍是旧进程）。
func (h *Helper) rollbackWith(ctx context.Context, state *os.Root, rec workRecord, phase, code, detail string, restart bool) error {
	rec.Stage = stageRollingBack
	rec.ResultPhase = phase
	rec.ResultCode = code
	rec.ResultDetail = detail
	if err := h.saveRecord(rec); err != nil {
		h.log().Warn("保存回退中的工作区记录失败", "job_id", rec.JobID, "err", err)
	}

	cur, _ := sha256File(h.binPath())
	if cur != rec.PrevSHA256 {
		prevSum, err := sha256File(h.prevPath())
		if err != nil || prevSum != rec.PrevSHA256 {
			var d string
			if err != nil {
				d = fmt.Sprintf(".prev 不可用：%v（原因：%s）", err, detail)
			} else {
				d = fmt.Sprintf(".prev 不可用：摘要不匹配（原因：%s）", detail)
			}
			h.finish(state, &rec, &Result{JobID: rec.JobID, Phase: PhaseFailed, ReasonCode: ReasonRollbackFailed, Detail: d})
			return nil
		}
		if err := copyFileSync(h.prevPath(), h.newPath(), 0o755); err != nil {
			h.finish(state, &rec, &Result{JobID: rec.JobID, Phase: PhaseFailed, ReasonCode: ReasonRollbackFailed, Detail: err.Error()})
			return nil
		}
		if err := renameSync(h.newPath(), h.binPath()); err != nil {
			h.finish(state, &rec, &Result{JobID: rec.JobID, Phase: PhaseFailed, ReasonCode: ReasonRollbackFailed, Detail: err.Error()})
			return nil
		}
	}
	if err := h.rollbackV6Companion(rec); err != nil {
		h.finish(state, &rec, &Result{JobID: rec.JobID, Phase: PhaseFailed, ReasonCode: ReasonRollbackFailed, Detail: err.Error()})
		return nil
	}

	if !restart {
		h.finish(state, &rec, &Result{JobID: rec.JobID, Phase: phase, ReasonCode: code, Detail: detail})
		return nil
	}
	if err := h.Service.Restart(ctx, h.unit()); err != nil {
		h.finish(state, &rec, &Result{
			JobID:      rec.JobID,
			Phase:      PhaseFailed,
			ReasonCode: ReasonRollbackFailed,
			Detail:     fmt.Sprintf("装回旧版后重启失败：%v", err),
		})
		return nil
	}

	h.finish(state, &rec, &Result{JobID: rec.JobID, Phase: phase, ReasonCode: code, Detail: detail})
	return nil
}

func (h *Helper) finish(state *os.Root, rec *workRecord, res *Result) {
	if res != nil && state != nil {
		data, err := json.Marshal(res)
		if err != nil {
			h.log().Error("序列化结果失败", "job_id", res.JobID, "err", err)
		} else if err := writeState(state, FileResult, data); err != nil {
			h.log().Error("写入结果文件失败", "job_id", res.JobID, "err", err)
		}
		h.log().Warn("升级未成功结束", "job_id", res.JobID, "phase", res.Phase, "reason", res.ReasonCode)
	}
	if state != nil {
		_ = removeState(state, FileApplying)
		_ = removeState(state, FileHealthy)
	}
	// 工作区的 reverted 不删：它管的是下一次退回，不属于这一次任务
	for _, name := range []string{FileRequest, FileNext, FileV6Next, FileManifest, FileSignature} {
		_ = os.Remove(h.workFile(name))
	}
	// 工作区记录删掉之后才动 .prev：记录还在时 path 单元改跑 .prev 续做，先放回更早的那版，
	// 被打断后就由更早那版的助手续做（rolling_back 会重启服务、断流）。记录删不掉就不动，.prev.keep 留给下次 settleKeep。
	if err := os.Remove(h.workApplyingPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.log().Warn("删工作区 applying 失败，.prev 留到下次再放回", "err", err)
	} else {
		if res != nil && rec != nil && !rec.Revert {
			if cur, err := sha256File(h.binPath()); err == nil && cur == rec.PrevSHA256 {
				h.restorePrev(cur)
			}
			h.restoreV6Prev(*rec)
		}
		_ = os.Remove(h.keepPath())
		_ = os.Remove(h.v6KeepPath())
	}
	// 提前结束的路径可能留下半截的 .new / .tmp；.prev 留着给下次回退
	for _, p := range []string{h.newPath(), h.newPath() + ".tmp", h.prevPath() + ".tmp"} {
		_ = os.Remove(p)
	}
	h.cleanupV6Temps()
}

// settleKeep 在没有工作区记录时收拾上一次留下的 .prev.keep（finish 在删记录与放回之间被打断）：
// .prev 不在或与现装相同（这次没装成）就放回它，否则（装成了）删掉。
func (h *Helper) settleKeep() {
	if _, err := os.Lstat(h.keepPath()); err != nil {
		return
	}
	cur, err := sha256File(h.binPath())
	if err != nil {
		return
	}
	if sum, err := sha256File(h.prevPath()); err != nil || sum == cur {
		h.restorePrev(cur)
	}
	_ = os.Remove(h.keepPath())
}

// restorePrev：普通升级没装成、二进制已是换装前那一版时，把换装前的 .prev 放回去（摘要与修改时间不变，
// 退回窗口不被续期）；原来没有 .prev 的，删掉换装时拷的那份。否则 .prev 与现装相同，节点自检报 invalid，
// 面板判 backup_invalid，挡住下一次升级。
func (h *Helper) restorePrev(cur string) {
	if err := renameSync(h.keepPath(), h.prevPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.log().Warn("放回上一版副本失败", "err", err)
	}
	if sum, err := sha256File(h.prevPath()); err == nil && sum == cur {
		if err := os.Remove(h.prevPath()); err != nil {
			h.log().Warn("删掉与现装相同的 .prev 失败", "err", err)
		}
	}
}
