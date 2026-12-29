package upgrade

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// stageV6Core 在暂存阶段下载伴生 V6 rn_server_bin、核对清单 SHA-256 并运行 --self-check（5 秒超时）。
// 任一步失败即返回错误，由 Agent.Stage 的 defer 统一清掉全部暂存件，绝不写 request 或触发重启。
func (a *Agent) stageV6Core(ctx context.Context, req StageRequest, v6 *V6CoreArtifact) error {
	rawURL := strings.TrimSpace(req.V6CoreURL)
	if rawURL == "" {
		var err error
		rawURL, err = deriveV6CoreURL(req.BinaryURL, v6.File)
		if err != nil {
			return err
		}
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return Errorf(ReasonDownloadFailed, "V6 内核下载地址无效")
	}
	if !schemeAllowed(u.Scheme, a.AllowHTTP) || u.Host == "" {
		return Errorf(ReasonDownloadFailed, "V6 内核下载地址必须是 https")
	}

	v6Tmp := filepath.Join(a.Dir, FileV6NextTmp)
	if err := a.downloadV6(ctx, rawURL, v6.SHA256, v6Tmp, a.maxBytes()); err != nil {
		return err
	}
	checkFn := a.V6SelfCheck
	if checkFn == nil {
		checkFn = runV6SelfCheck
	}
	if err := checkFn(ctx, v6Tmp); err != nil {
		_ = os.Remove(v6Tmp)
		return err
	}
	if err := os.Rename(v6Tmp, filepath.Join(a.Dir, FileV6Next)); err != nil {
		return Errorf(ReasonDownloadFailed, "重命名暂存 V6 内核失败：%v", err)
	}
	return nil
}

// deriveV6CoreURL 按主程序下载地址同目录拼接伴生 V6 工件地址（保留 scheme/host/查询参数；错误文本不回显查询串）。
func deriveV6CoreURL(binaryURL, v6File string) (string, error) {
	if !validArtifactFileName(v6File) {
		return "", Errorf(ReasonManifestInvalid, "v6_core 文件名不合规")
	}
	u, err := url.Parse(binaryURL)
	if err != nil {
		return "", Errorf(ReasonDownloadFailed, "V6 内核下载地址无效")
	}
	dir := path.Dir(u.Path)
	if dir == "." || dir == "" {
		u.Path = "/" + v6File
	} else {
		u.Path = path.Join(dir, v6File)
	}
	u.RawPath = ""
	return u.String(), nil
}

// runV6SelfCheck 在暂存阶段以低权限执行新 rn_server_bin --self-check（硬超时 5 秒，退出码必须为 0）。
func runV6SelfCheck(ctx context.Context, binPath string) error {
	fi, err := os.Lstat(binPath)
	if err != nil {
		return Errorf(ReasonApplyFailed, "V6 内核暂存文件不可读：%v", err)
	}
	if !fi.Mode().IsRegular() {
		return Errorf(ReasonApplyFailed, "V6 内核暂存文件不是普通文件")
	}
	if err := os.Chmod(binPath, 0o700); err != nil {
		return Errorf(ReasonApplyFailed, "设置 V6 内核暂存文件执行权限失败：%v", err)
	}
	checkCtx, cancel := context.WithTimeout(ctx, V6SelfCheckTimeout)
	defer cancel()

	cmd := exec.CommandContext(checkCtx, binPath, "--self-check")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if errors.Is(checkCtx.Err(), context.DeadlineExceeded) {
			return Errorf(ReasonApplyFailed, "V6 内核自检超时（超过 %d 秒）", int(V6SelfCheckTimeout.Seconds()))
		}
		detail := strings.TrimSpace(strings.ToValidUTF8(string(out), "?"))
		if len(detail) > 200 {
			detail = detail[:200]
		}
		if detail == "" {
			return Errorf(ReasonApplyFailed, "V6 内核自检失败：%v", err)
		}
		return Errorf(ReasonApplyFailed, "V6 内核自检失败：%s", detail)
	}
	return nil
}

// v6BinPath 返回 V6 rn_server_bin 的目标路径：显式配置优先；测试指定非缺省 BinPath 时默认落同目录，生产缺省 /usr/local/bin/rn_server_bin。
func (h *Helper) v6BinPath() string {
	if h.V6BinPath != "" {
		return h.V6BinPath
	}
	if h.BinPath != "" && h.BinPath != DefaultBinPath {
		return filepath.Join(filepath.Dir(h.BinPath), "rn_server_bin")
	}
	return DefaultV6BinPath
}

func (h *Helper) v6PrevPath() string { return h.v6BinPath() + ".prev" }
func (h *Helper) v6KeepPath() string { return h.v6PrevPath() + ".keep" }
func (h *Helper) v6NewPath() string  { return h.v6BinPath() + ".new" }

// inspectV6File 检查目标路径是否为普通文件并返回其 SHA-256；不存在时返回 ("", false, nil)，符号链接等异常返回错误。
func inspectV6File(p string) (string, bool, error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !fi.Mode().IsRegular() {
		return "", false, fmt.Errorf("%s: 不是普通文件", p)
	}
	sum, err := sha256File(p)
	if err != nil {
		return "", false, err
	}
	return sum, true, nil
}

// prepareV6Install 在正式 rename 前准备 V6 伴生二进制的 .prev 备份与 .new 暂存件，并补齐 workRecord。
func (h *Helper) prepareV6Install(rec *workRecord, v6 *V6CoreArtifact) error {
	prevSHA, existed, err := inspectV6File(h.v6BinPath())
	if err != nil {
		return fmt.Errorf("检查现有 V6 内核失败：%w", err)
	}
	rec.V6TargetSHA256 = v6.SHA256
	rec.V6PrevSHA256 = prevSHA
	rec.V6PrevExisted = existed

	_ = os.Remove(h.v6KeepPath())
	if err := os.Link(h.v6PrevPath(), h.v6KeepPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.log().Warn("保留上一版 V6 内核副本失败，这次没装成时不放回", "job_id", rec.JobID, "err", err)
	}
	if existed {
		if err := copyFileSync(h.v6BinPath(), h.v6PrevPath(), 0o755); err != nil {
			return fmt.Errorf("备份现有 V6 内核失败：%w", err)
		}
	} else {
		_ = os.Remove(h.v6PrevPath())
	}
	if err := copyFileSync(h.workFile(FileV6Next), h.v6NewPath(), 0o755); err != nil {
		return fmt.Errorf("准备新版 V6 内核失败：%w", err)
	}
	return nil
}

// removeSync 删除文件并 fsync 其父目录（用于回滚此前不存在的伴生 V6 内核）。
func removeSync(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// rollbackV6Companion 将伴生 V6 内核成对回滚到升级前状态：原本存在则由 .prev 还原，原本不存在则删除新放入的文件。
func (h *Helper) rollbackV6Companion(rec workRecord) error {
	if rec.V6TargetSHA256 == "" && !rec.V6PrevExisted {
		return nil
	}
	if !rec.V6PrevExisted {
		if err := removeSync(h.v6BinPath()); err != nil {
			return fmt.Errorf("清理新增 V6 内核失败：%w", err)
		}
		return nil
	}
	cur, existed, err := inspectV6File(h.v6BinPath())
	if err == nil && existed && cur == rec.V6PrevSHA256 {
		return nil
	}
	prevSum, err := sha256File(h.v6PrevPath())
	if err != nil || prevSum != rec.V6PrevSHA256 {
		if err != nil {
			return fmt.Errorf("V6 内核 .prev 不可用：%w", err)
		}
		return errors.New("V6 内核 .prev 摘要不匹配")
	}
	if err := copyFileSync(h.v6PrevPath(), h.v6NewPath(), 0o755); err != nil {
		return fmt.Errorf("复制 V6 内核 .prev 失败：%w", err)
	}
	if err := renameSync(h.v6NewPath(), h.v6BinPath()); err != nil {
		return fmt.Errorf("恢复 V6 内核失败：%w", err)
	}
	return nil
}

// restoreV6Prev 在普通升级失败且 V6 内核已恢复为换装前状态时，放回更早的 .prev 或清理多余的 .prev。
func (h *Helper) restoreV6Prev(rec workRecord) {
	if rec.V6TargetSHA256 == "" {
		return
	}
	if !rec.V6PrevExisted {
		if err := renameSync(h.v6KeepPath(), h.v6PrevPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			h.log().Warn("放回上一版 V6 副本失败", "err", err)
		}
		return
	}
	cur, existed, err := inspectV6File(h.v6BinPath())
	if err != nil || !existed || cur != rec.V6PrevSHA256 {
		return
	}
	if err := renameSync(h.v6KeepPath(), h.v6PrevPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.log().Warn("放回上一版 V6 副本失败", "err", err)
	}
	if sum, err := sha256File(h.v6PrevPath()); err == nil && sum == cur {
		if err := os.Remove(h.v6PrevPath()); err != nil {
			h.log().Warn("删掉与现装相同的 V6 .prev 失败", "err", err)
		}
	}
}

func (h *Helper) cleanupV6Temps() {
	for _, p := range []string{h.v6NewPath(), h.v6NewPath() + ".tmp", h.v6PrevPath() + ".tmp", h.v6KeepPath()} {
		_ = os.Remove(p)
	}
}

func (h *Helper) settleV6Keep() {
	if _, err := os.Lstat(h.v6KeepPath()); err != nil {
		return
	}
	cur, existed, err := inspectV6File(h.v6BinPath())
	if err == nil {
		if !existed {
			_ = renameSync(h.v6KeepPath(), h.v6PrevPath())
		} else if sum, perr := sha256File(h.v6PrevPath()); perr != nil || sum == cur {
			_ = renameSync(h.v6KeepPath(), h.v6PrevPath())
			if sum2, perr2 := sha256File(h.v6PrevPath()); perr2 == nil && sum2 == cur {
				_ = os.Remove(h.v6PrevPath())
			}
		}
	}
	_ = os.Remove(h.v6KeepPath())
}
