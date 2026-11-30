package nettune

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	confFile    = "/etc/sysctl.d/99-pandora-net.conf"
	modulesFile = "/etc/modules-load.d/pandora-bbr.conf"
	backupFile  = "/var/lib/pandora-native/net-backup.json"
)

// Runner 执行外部命令（只用来 modprobe）；生产传 ExecModprobe，测试传假的。
type Runner func(name string, args ...string) error

// Result 是应用结果。
type Result struct {
	Applied []Setting
	Skipped []string // 本机内核不支持而没写的键
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadBBR 尽力加载 tcp_bbr 模块（已内建或已加载时无副作用），失败不报错：之后 Read 看可用列表即可。
func LoadBBR(run Runner) {
	if run != nil {
		_ = run("modprobe", "tcp_bbr")
	}
}

// Apply 把方案写进内核并持久化：先存旧值（已有备份不覆盖，保证还原回到最初状态），再逐键写 /proc/sys，
// 最后写 sysctl.d 配置，只含真正写成功的键。不重启、不动网卡。
func Apply(root string, plan Plan) (Result, error) {
	var res Result
	if plan.Skip || len(plan.Settings) == 0 {
		return res, errors.New("方案为空，没有可应用的参数")
	}
	bak := filepath.Join(root, backupFile)
	if _, err := os.Stat(bak); errors.Is(err, os.ErrNotExist) {
		old := make(map[string]string, len(plan.Settings))
		for _, st := range plan.Settings {
			if v, ok := readTrim(sysctlPath(root, st.Key)); ok {
				old[st.Key] = v
			}
		}
		b, err := json.MarshalIndent(old, "", "  ")
		if err != nil {
			return res, err
		}
		if err := writeAtomic(bak, b, 0o600); err != nil {
			return res, fmt.Errorf("保存旧参数失败：%w", err)
		}
	}
	for _, st := range plan.Settings {
		if err := os.WriteFile(sysctlPath(root, st.Key), []byte(st.Value), 0o644); err != nil {
			res.Skipped = append(res.Skipped, st.Key)
			continue
		}
		res.Applied = append(res.Applied, st)
	}
	var sb strings.Builder
	sb.WriteString("# 由 pandora-native net-tune 生成；还原用 pandora-native net-restore\n")
	for _, st := range res.Applied {
		fmt.Fprintf(&sb, "%s = %s\n", st.Key, st.Value)
	}
	if err := writeAtomic(filepath.Join(root, confFile), []byte(sb.String()), 0o644); err != nil {
		return res, fmt.Errorf("写 sysctl 配置失败：%w", err)
	}
	for _, st := range res.Applied {
		if st.Key == "net.ipv4.tcp_congestion_control" {
			if err := writeAtomic(filepath.Join(root, modulesFile), []byte("tcp_bbr\n"), 0o644); err != nil {
				return res, fmt.Errorf("写模块自启配置失败：%w", err)
			}
		}
	}
	return res, nil
}

// Restore 把 Apply 前的旧值写回，并删除配置与模块自启文件、备份。没有备份时返回错误（说明没调过）。
func Restore(root string) (int, error) {
	bak := filepath.Join(root, backupFile)
	b, err := os.ReadFile(bak)
	if err != nil {
		return 0, fmt.Errorf("没有可还原的备份（%s）：%w", backupFile, err)
	}
	var old map[string]string
	if err := json.Unmarshal(b, &old); err != nil {
		return 0, fmt.Errorf("备份文件损坏：%w", err)
	}
	n := 0
	for k, v := range old {
		if os.WriteFile(sysctlPath(root, k), []byte(v), 0o644) == nil {
			n++
		}
	}
	for _, p := range []string{confFile, modulesFile, backupFile} {
		if err := os.Remove(filepath.Join(root, p)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return n, err
		}
	}
	return n, nil
}
