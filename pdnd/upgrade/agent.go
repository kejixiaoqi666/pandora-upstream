package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// StageRequest 是面板下发的单次暂存升级请求。
type StageRequest struct {
	JobID            string
	Manifest         []byte
	Signature        []byte
	BinaryURL        string
	V6CoreURL        string // 可选显式 V6 内核下载地址；为空且清单含 v6_core 时按 BinaryURL 同目录推导
	ConfirmWithinSec uint32
}

// Agent 在 pandora 用户态目录里验签、下载并写出 request，供 path 单元拉起助手。
type Agent struct {
	Dir          string
	Keyring      *Keyring
	BuildSerial  uint64
	GOARCH       string
	BinarySHA256 string
	AllowHTTP    bool
	Transport    http.RoundTripper
	MaxBytes     int64
	BinPath      string           // 空即 DefaultBinPath；退回预检读旁边的 .prev
	Now          func() time.Time // nil 即 time.Now
	// V6SelfCheck 覆盖 V6 伴生内核的 --self-check 预检（nil 即真实运行 --self-check，5 秒超时）。
	V6SelfCheck func(ctx context.Context, path string) error
	// Draining 为真表示上一代进程还在排空交接前的连接：这时再交接会被运行中的进程拒绝，
	// 而结束上一代会断掉它手里的连接，所以在暂存之前就以 draining 推迟，排空后面板再发即可。
	Draining func() bool
	Log      *slog.Logger
	previous backupCheck
}

const drainingDetail = "上一代进程还在排空连接，推迟这次升级"

func (a *Agent) binPath() string {
	if a.BinPath != "" {
		return a.BinPath
	}
	return DefaultBinPath
}

func (a *Agent) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Agent) logger() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

func (a *Agent) maxBytes() int64 {
	if a.MaxBytes > 0 {
		return a.MaxBytes
	}
	return MaxBinaryBytes
}

func (a *Agent) removeStagingFiles() {
	for _, name := range []string{FileNextTmp, FileNext, FileV6NextTmp, FileV6Next, FileManifest, FileSignature} {
		_ = os.Remove(filepath.Join(a.Dir, name))
	}
}

// Stage 验签后下载二进制并原子写出 manifest、签名与 request。
// 失败时暂存件都清掉，只有没下完的二进制（next.part 与它的记录）留给同一个目标的下一次接着下。
func (a *Agent) Stage(ctx context.Context, req StageRequest) error {
	if !ValidJobID(req.JobID) {
		return Errorf(ReasonManifestInvalid, "任务 id 格式不对")
	}
	if int64(len(req.Manifest)) > MaxManifestBytes {
		return Errorf(ReasonManifestInvalid, "发布清单超过最大大小限制（%d 字节）", MaxManifestBytes)
	}
	if int64(len(req.Signature)) > MaxSignatureBytes {
		return Errorf(ReasonSignatureInvalid, "签名文件超过最大大小限制（%d 字节）", MaxSignatureBytes)
	}

	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return Errorf(ReasonDownloadFailed, "建暂存目录失败：%v", err)
	}

	if _, err := os.Lstat(filepath.Join(a.Dir, FileRequest)); err == nil {
		return Errorf(ReasonBusy, "已有一次升级在进行")
	}
	if _, err := os.Lstat(filepath.Join(a.Dir, FileApplying)); err == nil {
		return Errorf(ReasonBusy, "已有一次升级在进行")
	}
	if a.Draining != nil && a.Draining() {
		return Errorf(ReasonDraining, drainingDetail)
	}

	m, art, err := Check(a.Keyring, req.Manifest, req.Signature, a.BuildSerial, a.GOARCH)
	if err != nil {
		return err
	}

	u, err := url.Parse(req.BinaryURL)
	if err != nil {
		// url.Parse 的错误里带完整地址（查询串可能有令牌），不往外带。
		return Errorf(ReasonDownloadFailed, "下载地址无效")
	}
	if !schemeAllowed(u.Scheme, a.AllowHTTP) || u.Host == "" {
		return Errorf(ReasonDownloadFailed, "下载地址必须是 https")
	}

	a.removeStagingFiles()
	committed := false
	defer func() {
		if !committed {
			a.removeStagingFiles()
		}
	}()

	tmpPath := filepath.Join(a.Dir, FileNextTmp)
	if err := a.download(ctx, req.BinaryURL, art.SHA256, tmpPath, a.maxBytes()); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, filepath.Join(a.Dir, FileNext)); err != nil {
		return Errorf(ReasonDownloadFailed, "重命名暂存二进制失败：%v", err)
	}
	if art.V6Core != nil {
		if err := a.stageV6Core(ctx, req, art.V6Core); err != nil {
			return err
		}
	}
	if err := writeFileAtomic(a.Dir, FileManifest, req.Manifest, 0o644); err != nil {
		return Errorf(ReasonDownloadFailed, "写入清单失败：%v", err)
	}
	if err := writeFileAtomic(a.Dir, FileSignature, req.Signature, 0o644); err != nil {
		return Errorf(ReasonDownloadFailed, "写入签名失败：%v", err)
	}

	reqBody, err := json.Marshal(Request{
		JobID:            req.JobID,
		ConfirmWithinSec: req.ConfirmWithinSec,
	})
	if err != nil {
		return Errorf(ReasonDownloadFailed, "序列化 request 失败：%v", err)
	}
	if err := writeFileAtomic(a.Dir, FileRequest, reqBody, 0o644); err != nil {
		return Errorf(ReasonDownloadFailed, "写入 request 失败：%v", err)
	}

	committed = true

	a.logger().Info("升级暂存完成",
		slog.String("job_id", req.JobID),
		slog.String("version", m.Version),
		slog.Uint64("serial", m.Serial),
	)
	return nil
}

// Revert 预检后写出 revert 请求，让助手把 .prev 装回去。这里只是早点把明显不行的情况挡回给面板，
// 权威检查（含不许退回到刚退回时换下来的那一版）在 root 助手里做。ctx 不用：没有网络与耗时操作。
func (a *Agent) Revert(_ context.Context, jobID string, confirmWithinSec uint32) error {
	if !ValidJobID(jobID) {
		return Errorf(ReasonApplyFailed, "任务 id 格式不对")
	}
	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return Errorf(ReasonApplyFailed, "建暂存目录失败：%v", err)
	}
	if _, err := os.Lstat(filepath.Join(a.Dir, FileRequest)); err == nil {
		return Errorf(ReasonBusy, "已有一次升级在进行")
	}
	if _, err := os.Lstat(filepath.Join(a.Dir, FileApplying)); err == nil {
		return Errorf(ReasonBusy, "已有一次升级在进行")
	}
	if a.Draining != nil && a.Draining() {
		return Errorf(ReasonDraining, drainingDetail)
	}

	prev := a.binPath() + ".prev"
	fi, err := os.Lstat(prev)
	if err != nil || !fi.Mode().IsRegular() {
		return Errorf(ReasonApplyFailed, "没有可退回的上一版")
	}
	if !prevWithinRevertWindow(fi.ModTime(), a.now()) {
		return Errorf(ReasonApplyFailed, "没有 %d 小时内可退回的上一版", int(RevertWindow.Hours()))
	}
	sum, err := sha256File(prev)
	if err != nil {
		return Errorf(ReasonApplyFailed, "读不了上一版：%v", err)
	}
	if sum == a.BinarySHA256 {
		return Errorf(ReasonApplyFailed, "上一版与现在运行的是同一版")
	}

	a.removeStagingFiles()
	a.removePartial()
	reqBody, err := json.Marshal(Request{JobID: jobID, ConfirmWithinSec: confirmWithinSec, Revert: true})
	if err != nil {
		return Errorf(ReasonApplyFailed, "序列化 request 失败：%v", err)
	}
	if err := writeFileAtomic(a.Dir, FileRequest, reqBody, 0o644); err != nil {
		return Errorf(ReasonApplyFailed, "写入 request 失败：%v", err)
	}
	a.logger().Info("退回请求已写出", slog.String("job_id", jobID))
	return nil
}

// MarkHealthy 若 applying 中的摘要与本进程一致，则写出 healthy。
func (a *Agent) MarkHealthy() (bool, error) {
	path := filepath.Join(a.Dir, FileApplying)
	data, err := readSmallFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}

	var m Marker
	if err := json.Unmarshal(data, &m); err != nil {
		return false, fmt.Errorf("解析 applying 失败: %w", err)
	}
	if !ValidJobID(m.JobID) || m.SHA256 == "" || m.SHA256 != a.BinarySHA256 {
		return false, nil
	}

	body, err := json.Marshal(Marker{JobID: m.JobID, SHA256: m.SHA256})
	if err != nil {
		return false, err
	}
	if err := writeFileAtomic(a.Dir, FileHealthy, body, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// Result 读取助手写入的结果文件；不存在时返回 (nil, nil)。
func (a *Agent) Result() (*Result, error) {
	path := filepath.Join(a.Dir, FileResult)
	data, err := readSmallFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var r Result
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("解析 result 失败: %w", err)
	}
	if r.Phase != PhaseFailed && r.Phase != PhaseRolledBack {
		return nil, fmt.Errorf("result phase 无效: %q", r.Phase)
	}
	return &r, nil
}

// RemoveResult 仅当磁盘上的 result 与 r 四字段完全一致时才删除。
func (a *Agent) RemoveResult(r *Result) error {
	if r == nil {
		return nil
	}
	cur, err := a.Result()
	if err != nil {
		return err
	}
	if cur == nil {
		return nil
	}
	if cur.JobID != r.JobID || cur.Phase != r.Phase || cur.ReasonCode != r.ReasonCode || cur.Detail != r.Detail {
		return nil
	}
	return os.Remove(filepath.Join(a.Dir, FileResult))
}

// writeFileAtomic 在 dir 下原子写入 name。
func writeFileAtomic(dir, name string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// readSmallFile 读取普通小文件；不存在时返回可被 errors.Is(..., fs.ErrNotExist) 识别的错误。
func readSmallFile(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("不是普通文件: %s", path)
	}
	if st.Size() > MaxSmallFileBytes {
		return nil, fmt.Errorf("文件超过大小上限 %d 字节", MaxSmallFileBytes)
	}
	return os.ReadFile(path)
}
