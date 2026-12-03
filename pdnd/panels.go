package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/aegispanel/nodeagent/panel"
)

// 一个进程接入多个面板（多机场共用一台服务器）。
//
// 主面板就是 config.json 的 panel 段，向后兼容，安装器只管它。其余面板写在 config.json 的 panels 数组里，
// 或者一个面板一个文件放在配置文件同目录的 panels.d/<名字>.json（pandora-native add-panel 写的就是这个）。
// 每个面板有自己的身份目录、自己的落盘缓存和证书目录（<cache_dir>/panels/<名字>/），会话、流量缓冲、
// 上报与回执彼此独立；共用的只有同一个内核（进程级的端口登记表）和进程本身。

// primaryPanelName 是主面板（panel 段）在日志与诊断里的名字，不许用作额外面板的名字。
const primaryPanelName = "main"

// panelDropinDir 是额外面板的抽屉目录名，位于配置文件所在目录。
const panelDropinDir = "panels.d"

var panelNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// panelEntry 是一个额外面板。
type panelEntry struct {
	// Name 是面板的短名：小写字母、数字和连字符，最长 32 位。它出现在日志里，也是目录名。
	Name string `json:"name"`
	// Address 是面板节点通道的 host:port（只给 host 时补缺省端口 9443）。
	Address string `json:"address"`
	// Channels 是备用通道串（同 panel.channels），空即只有 gRPC。
	Channels string `json:"channels"`
	// IdentityDir 是 enroll 写下的身份目录；缺省 <cache_dir>/panels/<名字>/identity。
	IdentityDir string `json:"identity_dir"`
}

// panelSpec 是启动时要接入的一个面板，主面板在最前，其余按配置顺序（数组在前，抽屉按文件名排序在后）。
type panelSpec struct {
	Name        string
	Primary     bool
	Address     string
	Channels    []panel.Channel
	IdentityDir string
	// StateDir 是这个面板的落盘缓存根目录：主面板就是 cache_dir（与升级前一致），其余在 <cache_dir>/panels/<名字>。
	StateDir string
}

func (s panelSpec) acmeDir() string { return filepath.Join(s.StateDir, "acme") }

// policyFile 是面板下发的通道优先序的落盘位置。
func (s panelSpec) policyFile() string { return filepath.Join(s.StateDir, "transport.json") }

func panelStateDir(root, name string) string { return filepath.Join(root, "panels", name) }

func (e panelEntry) validate() error {
	if e.Name == primaryPanelName {
		return fmt.Errorf("面板名 %q 留给主面板（panel 段）", primaryPanelName)
	}
	if !panelNameRE.MatchString(e.Name) {
		return fmt.Errorf("面板名 %q 不合规：只许小写字母、数字和连字符，以字母或数字开头，最长 32 位", e.Name)
	}
	if _, _, err := panel.PanelHost(e.Address); err != nil {
		return fmt.Errorf("面板 %s 的 address: %w", e.Name, err)
	}
	if _, err := panel.ParseChannels(e.Channels); err != nil {
		return fmt.Errorf("面板 %s 的 channels: %w", e.Name, err)
	}
	return nil
}

// panelSpecs 列出要接入的全部面板，主面板在前。配置已在加载时校验过，这里的解析不会失败。
func (c *config) panelSpecs() []panelSpec {
	mainChannels, _ := panel.ParseChannels(c.Panel.Channels)
	specs := []panelSpec{{
		Name: primaryPanelName, Primary: true, Address: c.Panel.Address, Channels: mainChannels,
		IdentityDir: c.identityDir(), StateDir: c.stateDir(),
	}}
	for _, e := range c.Panels {
		dir := strings.TrimSpace(e.IdentityDir)
		stateDir := panelStateDir(c.stateDir(), e.Name)
		if dir == "" {
			dir = filepath.Join(stateDir, "identity")
		}
		chs, _ := panel.ParseChannels(e.Channels)
		specs = append(specs, panelSpec{Name: e.Name, Address: e.Address, Channels: chs, IdentityDir: dir, StateDir: stateDir})
	}
	return specs
}

// validatePanels 查额外面板的形状与相互冲突：名字不重、身份目录不重（两个条目指向同一个身份，
// 会把同一台服务器的流量报两遍）。
func (c *config) validatePanels() error {
	names := map[string]bool{}
	for _, e := range c.Panels {
		if err := e.validate(); err != nil {
			return err
		}
		if names[e.Name] {
			return fmt.Errorf("面板名 %q 出现了不止一次", e.Name)
		}
		names[e.Name] = true
	}
	dirs := map[string]string{}
	for _, s := range c.panelSpecs() {
		key := filepath.Clean(s.IdentityDir)
		if other, dup := dirs[key]; dup {
			return fmt.Errorf("面板 %s 与 %s 的身份目录相同（%s）：每个面板要有自己的身份", s.Name, other, key)
		}
		dirs[key] = s.Name
	}
	return nil
}

// loadPanelDropins 读 dir 下的 *.json，每个文件是一个面板。目录不存在算没有；文件名（去掉 .json）
// 就是面板名，文件里写了 name 的必须一致。按文件名排序，顺序因此固定（同机端口冲突时的赢家取决于它）。
func loadPanelDropins(dir string) ([]panelEntry, error) {
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读 %s: %w", dir, err)
	}
	var names []string
	for _, f := range files {
		if !f.IsDir() && strings.HasSuffix(f.Name(), ".json") {
			names = append(names, f.Name())
		}
	}
	sort.Strings(names)
	var out []panelEntry
	for _, name := range names {
		path := filepath.Join(dir, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var e panelEntry
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		stem := strings.TrimSuffix(name, ".json")
		if e.Name == "" {
			e.Name = stem
		} else if e.Name != stem {
			return nil, fmt.Errorf("%s: 文件名 %q 与里面的 name %q 不一致", path, stem, e.Name)
		}
		out = append(out, e)
	}
	return out, nil
}
