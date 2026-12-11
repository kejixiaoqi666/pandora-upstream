package upgrade

import (
	"context"
	"fmt"
)

// resume 在工作区已有 applying 记录时续做确认或回退。
//
// 退回（rec.Revert）的记录同样适用，不另起分支：Target 是原来的 .prev、Prev 是退回前装着的版本。
// installing 时 cur==Target 说明已换上旧版，续做确认；cur==Prev 说明二进制还没换：.new 已是要退回到的那一版时
// （.prev 可能已拷成退回前那一版，.new 是旧版唯一的一份）把换装做完，否则 .prev 还是旧版，报「现有安装没动」。回退装回的 .prev 此时就是退回前那一版，摘要核对 Prev 照常成立。
// 被打断在「.prev 拷成退回前那一版」之前时，path 单元跑的是更旧的 .prev：它不认 revert 字段，
// 但此时 cur==Prev，走的是同一条「现有安装没动」，结局一样。
func (h *Helper) resume(ctx context.Context, rec workRecord) error {
	state, err := openStateDir(h.stateParent())
	if err != nil {
		h.log().Warn("打开暂存目录失败，跳过对 pandora 目录的读写", "err", err)
		state = nil
	} else {
		defer state.Close()
	}

	cur, _ := sha256File(h.binPath())
	now := h.now().Unix()

	switch rec.Stage {
	case stageInstalling:
		if cur == rec.TargetSHA256 {
			rec.Stage = stageInstalled
			rec.StartedAt = now
			if err := h.saveRecord(rec); err != nil {
				h.log().Warn("保存续做记录失败", "job_id", rec.JobID, "err", err)
			}
			return h.confirm(ctx, state, rec, true)
		}
		if cur == rec.PrevSHA256 && rec.Revert {
			// 退回在「.prev 拷成退回前那一版」之后、换装之前被打断：要退回到的那一版只剩 .new 这一份，不能交给 finish 删掉
			if sum, _ := sha256File(h.newPath()); sum == rec.TargetSHA256 {
				return h.swapReverted(ctx, state, rec)
			}
		}
		if cur == rec.PrevSHA256 {
			h.finish(state, &rec, &Result{
				JobID:      rec.JobID,
				Phase:      PhaseFailed,
				ReasonCode: ReasonApplyFailed,
				Detail:     "助手被打断，现有安装没动",
			})
			return nil
		}
		return h.rollback(ctx, state, rec, PhaseFailed, ReasonApplyFailed, "助手被打断后二进制不明")

	case stageInstalled:
		if cur != rec.TargetSHA256 {
			return h.rollback(ctx, state, rec, PhaseFailed, ReasonApplyFailed, "二进制已被替换成别的版本")
		}
		if rec.Resumed {
			if h.healthyOK(state, rec) {
				return h.success(state, rec)
			}
			sec := int(ClampConfirm(rec.ConfirmWithinSec).Seconds())
			return h.rollback(ctx, state, rec, PhaseRolledBack, ReasonConfirmTimeout,
				fmt.Sprintf("新进程 %d 秒内没连上面板，已装回旧版", sec))
		}
		rec.Resumed = true
		rec.StartedAt = now
		if err := h.saveRecord(rec); err != nil {
			h.log().Warn("保存续做记录失败", "job_id", rec.JobID, "err", err)
		}
		return h.confirm(ctx, state, rec, true)

	case stageRollingBack:
		phase, code, detail := rec.ResultPhase, rec.ResultCode, rec.ResultDetail
		if phase == "" {
			phase = PhaseRolledBack
		}
		if code == "" {
			code = ReasonConfirmTimeout
		}
		if detail == "" {
			detail = "助手被打断后继续回退"
		}
		return h.rollback(ctx, state, rec, phase, code, detail)

	default:
		return h.rollback(ctx, state, rec, PhaseFailed, ReasonApplyFailed, "工作区记录不认识")
	}
}
