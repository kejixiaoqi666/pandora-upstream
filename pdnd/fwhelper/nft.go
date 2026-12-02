package fwhelper

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// nftBinaries 是助手会用的 nft 路径：固定列表，不查 PATH（助手以 root 运行，不能被环境变量牵着走）。
var nftBinaries = []string{"/usr/sbin/nft", "/sbin/nft", "/usr/bin/nft"}

// FindNft 返回本机的 nft 可执行文件；没有返回空串。
func FindNft() string {
	for _, p := range nftBinaries {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// ExecRunner 经 nft 命令行执行。脚本走标准输入，环境清空。
type ExecRunner struct {
	Bin     string
	Timeout time.Duration
}

func (r ExecRunner) run(ctx context.Context, stdin string, args ...string) (string, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := strings.TrimSpace(out.String())
	if len(text) > 600 {
		text = text[:600] + "…"
	}
	if err != nil {
		return text, fmt.Errorf("%w: %s", err, text)
	}
	return text, nil
}

func (r ExecRunner) Check(ctx context.Context, script string) error {
	_, err := r.run(ctx, script, "-c", "-f", "-")
	return err
}

func (r ExecRunner) Apply(ctx context.Context, script string) error {
	_, err := r.run(ctx, script, "-f", "-")
	return err
}

func (r ExecRunner) Snapshot(ctx context.Context) (Snapshot, error) {
	var snap Snapshot
	for _, name := range []string{"scanners4", "scanners6"} {
		out, err := r.runRaw(ctx, "-j", "list", "set", "inet", TableName, name)
		if err != nil {
			return Snapshot{}, err
		}
		flagged, err := ParseSnapshotSet(out)
		if err != nil {
			return Snapshot{}, err
		}
		snap.Flagged = append(snap.Flagged, flagged...)
	}
	out, err := r.runRaw(ctx, "-j", "list", "counters", "table", "inet", TableName)
	if err != nil {
		return Snapshot{}, err
	}
	snap.DenyDropped, snap.ScanFlagged, snap.ScanDropped, err = ParseSnapshotCounters(out)
	if err != nil {
		return Snapshot{}, err
	}
	if len(snap.Flagged) > maxFlagged {
		snap.Flagged = snap.Flagged[:maxFlagged]
	}
	return snap, nil
}

// runRaw 与 run 一样，但只返回标准输出（JSON 不能混进标准错误）且不截断。
func (r ExecRunner) runRaw(ctx context.Context, args ...string) ([]byte, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func (r ExecRunner) TableExists(ctx context.Context) (bool, error) {
	text, err := r.run(ctx, "", "list", "table", "inet", TableName)
	if err == nil {
		return true, nil
	}
	if strings.Contains(text, "No such file or directory") {
		return false, nil
	}
	return false, err
}

// ListeningTCPPorts 读 procRoot/net/tcp 与 tcp6，返回处于 LISTEN 状态的本地端口。
// 读不到 tcp（没有 IPv4 栈以外的情况）是错误；tcp6 不存在（内核没开 IPv6）不算错。
func ListeningTCPPorts(procRoot string) ([]uint16, error) {
	seen := map[uint16]bool{}
	for i, name := range []string{"tcp", "tcp6"} {
		ports, err := listenPortsFile(filepath.Join(procRoot, "net", name))
		if err != nil {
			if i == 1 && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		for _, p := range ports {
			seen[p] = true
		}
	}
	out := make([]uint16, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	return unionPorts(out, nil), nil
}

func listenPortsFile(path string) ([]uint16, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []uint16
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// 表头那一行第 4 列是 "st"，不是 "0A"，和别的杂行一起被下面这个条件滤掉
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 || fields[3] != "0A" {
			continue
		}
		i := strings.LastIndexByte(fields[1], ':')
		if i < 0 {
			continue
		}
		n, err := strconv.ParseUint(fields[1][i+1:], 16, 16)
		if err != nil {
			continue
		}
		out = append(out, uint16(n))
	}
	return out, sc.Err()
}
