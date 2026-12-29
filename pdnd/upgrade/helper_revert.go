package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// revertedRecord 是工作区 reverted 文件：最近一次退回成功时被换下来的那一版的摘要。
// 那一版此后就是 .prev，不许再把它「退回」装上，免得两版来回翻（那等于绕过 serial 检查的升级）。
// 它不属于哪一次任务：finish 与 removeWorkArtifacts 都不删，普通升级也不动它。
type revertedRecord struct {
	SHA256 string `json:"sha256"`
}

// revert 把 .prev（上一次在线升级之前的那一版）装回去。这里是权威检查：节点进程的预检只是提前挡一下。
//
// 顺序与升级相同的地方在于「先存工作区记录、再动 /usr/local/bin」：拷 .prev → .new 并核对，存记录，
// 再把现在的二进制拷成 .prev（于是 .prev 成了退回前那一版，确认超时的 rollback 照常把它装回来，
// 被打断时 path 单元改跑的 .prev 也是带本功能的那一版），最后 .new 改名成二进制、重启等确认。
func (h *Helper) revert(ctx context.Context, state *os.Root, req Request) error {
	fail := func(detail string) error {
		h.finish(state, nil, &Result{JobID: req.JobID, Phase: PhaseFailed, ReasonCode: ReasonApplyFailed, Detail: detail})
		return nil
	}

	cur, err := sha256File(h.binPath())
	if err != nil {
		return fail("读不到现有二进制")
	}
	fi, err := os.Lstat(h.prevPath())
	if err != nil || !fi.Mode().IsRegular() {
		return fail("没有可退回的上一版")
	}
	prevSum, err := sha256File(h.prevPath())
	if err != nil {
		return fail(fmt.Sprintf("读不了上一版：%v", err))
	}
	if prevSum == cur {
		return fail("上一版与现在装着的是同一版")
	}
	if !prevWithinRevertWindow(fi.ModTime(), h.now()) {
		return fail(fmt.Sprintf("没有 %d 小时内可退回的上一版", int(RevertWindow.Hours())))
	}
	last, err := h.lastReverted()
	if err != nil {
		return fail(fmt.Sprintf("读不了上次退回的记录：%v", err))
	}
	if last == prevSum {
		return fail("上一版是上次退回时换下来的那一版，不能再退回去")
	}
	// 先记下「这次会换下来的那一版」再动任何文件：写不上就不退（否则退回成功后没有记录，pandora 用户再写一条
	// revert 请求就能把它装回来，等于绕过 serial 的升级）。退回没成也留着它无妨：那时 .prev 仍是旧版，不等于它。
	if err := h.recordReverted(cur); err != nil {
		return fail(fmt.Sprintf("记不下退回记录：%v", err))
	}

	// 到这里 .prev 还没被覆盖：失败只需 finish（它会删掉半截的 .new）
	if err := copyFileSync(h.prevPath(), h.newPath(), 0o755); err != nil {
		return fail(err.Error())
	}
	if sum, err := sha256File(h.newPath()); err != nil || sum != prevSum {
		return fail("拷出的上一版摘要不符")
	}
	rec := workRecord{
		JobID:            req.JobID,
		TargetSHA256:     prevSum,
		PrevSHA256:       cur,
		ConfirmWithinSec: req.ConfirmWithinSec,
		StartedAt:        h.now().Unix(),
		Stage:            stageInstalling,
		Revert:           true,
	}
	// 若伴生 V6 内核也有有效的 .prev 且与现装不同，成对退回；否则保持纯主程序退回行为不变。
	if v6Fi, v6Err := os.Lstat(h.v6PrevPath()); v6Err == nil && v6Fi.Mode().IsRegular() && prevWithinRevertWindow(v6Fi.ModTime(), h.now()) {
		if v6PrevSum, err := sha256File(h.v6PrevPath()); err == nil {
			if v6Cur, v6Existed, err := inspectV6File(h.v6BinPath()); err == nil && v6Existed && v6Cur != v6PrevSum {
				if err := copyFileSync(h.v6PrevPath(), h.v6NewPath(), 0o755); err != nil {
					return fail(fmt.Sprintf("准备退回 V6 内核失败：%v", err))
				}
				if sum, err := sha256File(h.v6NewPath()); err != nil || sum != v6PrevSum {
					return fail("拷出的上一版 V6 内核摘要不符")
				}
				rec.V6TargetSHA256 = v6PrevSum
				rec.V6PrevSHA256 = v6Cur
				rec.V6PrevExisted = true
			}
		}
	}
	if err := h.saveRecord(rec); err != nil {
		return fail(err.Error())
	}
	if err := copyFileSync(h.binPath(), h.prevPath(), 0o755); err != nil {
		return fail(err.Error())
	}
	if rec.V6TargetSHA256 != "" {
		if err := copyFileSync(h.v6BinPath(), h.v6PrevPath(), 0o755); err != nil {
			return fail(fmt.Sprintf("备份退回前 V6 内核失败：%v", err))
		}
	}

	return h.swapReverted(ctx, state, rec)
}

// swapReverted 把 .new（要退回到的那一版，此时唯一的一份）换成二进制，再重启等确认。.prev 已是退回前那一版，
// 所以这里失败时不能交给 finish（它会删掉 .new）：改名没生效就把 .new 放回 .prev 再报失败，旧版仍可再退。
// 首次退回与续做（helper_resume.go）都走这里。
func (h *Helper) swapReverted(ctx context.Context, state *os.Root, rec workRecord) error {
	if err := renameSync(h.newPath(), h.binPath()); err != nil {
		if cur, _ := sha256File(h.binPath()); cur != rec.TargetSHA256 {
			detail := fmt.Sprintf("换上上一版失败：%v", err)
			if cerr := copyFileSync(h.newPath(), h.prevPath(), 0o755); cerr != nil {
				detail += fmt.Sprintf("；放回 .prev 也失败：%v", cerr)
				// .new 是唯一一份旧版：不走 finish，留着工作区记录与 .new，下次助手起来续做
				h.log().Error("退回换装失败且放不回 .prev，保留 .new 与记录待续做", "job_id", rec.JobID, "err", cerr)
				return fmt.Errorf("%s", detail)
			}
			h.finish(state, &rec, &Result{JobID: rec.JobID, Phase: PhaseFailed, ReasonCode: ReasonApplyFailed, Detail: detail})
			return nil
		}
		// 改名已生效、只是目录没同步上：当作换上了，接着确认
		h.log().Warn("换上上一版后同步目录失败，照常确认", "job_id", rec.JobID, "err", err)
	}
	if rec.V6TargetSHA256 != "" {
		if err := renameSync(h.v6NewPath(), h.v6BinPath()); err != nil {
			if v6Cur, v6Existed, _ := inspectV6File(h.v6BinPath()); !v6Existed || v6Cur != rec.V6TargetSHA256 {
				return h.rollbackWith(ctx, state, rec, PhaseFailed, ReasonApplyFailed, fmt.Sprintf("换上上一版 V6 内核失败：%v", err), false)
			}
			h.log().Warn("换上上一版 V6 内核后同步目录失败，照常确认", "job_id", rec.JobID, "err", err)
		}
	}
	rec.Stage = stageInstalled
	rec.StartedAt = h.now().Unix()
	if err := h.saveRecord(rec); err != nil {
		h.log().Warn("更新工作区 applying 失败", "job_id", rec.JobID, "err", err)
	}
	// 新版还没被重启拉起，跑着的仍是退回前的进程：写不了确认标记时装回 .prev 不用重启
	return h.confirm(ctx, state, rec, false)
}

// lastReverted 读工作区 reverted 里记的摘要；没有这个文件时返回空串。
func (h *Helper) lastReverted() (string, error) {
	data, err := os.ReadFile(h.workFile(FileReverted))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var r revertedRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return "", err
	}
	return r.SHA256, nil
}

// recordReverted 记下这次退回会换下来的那一版（revert 动文件之前写，写不上就不退）。
func (h *Helper) recordReverted(sum string) error {
	data, err := json.Marshal(revertedRecord{SHA256: sum})
	if err != nil {
		return err
	}
	return writeFileSync(h.workFile(FileReverted), data, 0o600)
}
