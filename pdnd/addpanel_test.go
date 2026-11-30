package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aegispanel/nodeagent/panel"
)

type chownLog struct {
	mu    sync.Mutex
	paths []string
}

func (c *chownLog) chown(path string, uid, gid int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paths = append(c.paths, path)
	return nil
}

func (c *chownLog) touched(path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.paths {
		if p == path {
			return true
		}
	}
	return false
}

// addPanelFixture 备好一份主面板配置，并给出把 enroll 换成「直接写一套测试身份」的依赖。
func addPanelFixture(t *testing.T, extraConfig string) (configPath string, deps addPanelDeps, log *chownLog, enrolled *[]panel.EnrollOptions) {
	t.Helper()
	root := t.TempDir()
	configPath = filepath.Join(root, "etc", "config.json")
	writePanelTestFile(t, configPath, `{"cache_dir":"`+filepath.Join(root, "state")+`","panel":{"address":"main.example.test:9443"}`+extraConfig+`}`)
	log = &chownLog{}
	enrolled = &[]panel.EnrollOptions{}
	deps = addPanelDeps{
		enroll: func(_ context.Context, opts panel.EnrollOptions) (*panel.Identity, error) {
			*enrolled = append(*enrolled, opts)
			writeTestIdentity(t, opts.Dir, idOther)
			return panel.LoadIdentity(opts.Dir)
		},
		isRoot:      func() bool { return true },
		serviceUser: func() (int, int, error) { return 990, 991, nil },
		chown:       log.chown,
	}
	return configPath, deps, log, enrolled
}

func addPanelArgs(configPath string, extra ...string) []string {
	return append([]string{"--name", "second", "--panel", "second.example.test:9443", "--ca-sha256", "sha256:" + strings.Repeat("ab", 32), "--token-stdin", "--config", configPath}, extra...)
}

func TestAddPanelEnrollsAndWritesDropin(t *testing.T) {
	configPath, deps, log, enrolled := addPanelFixture(t, "")
	var out bytes.Buffer
	if err := runAddPanel(addPanelArgs(configPath), strings.NewReader("one-time-token\n"), &out, deps); err != nil {
		t.Fatal(err)
	}
	if len(*enrolled) != 1 {
		t.Fatalf("enroll 调用 %d 次", len(*enrolled))
	}
	opts := (*enrolled)[0]
	cfg, err := loadConfig(configPath)
	if err != nil {
		t.Fatalf("写完的配置加载不了：%v", err)
	}
	wantIdentity := filepath.Join(panelStateDir(cfg.stateDir(), "second"), "identity")
	if opts.Dir != wantIdentity || opts.Panel != "second.example.test:9443" || opts.Token != "one-time-token" {
		t.Fatalf("enroll 参数 = %+v，期望身份目录 %s", opts, wantIdentity)
	}
	specs := cfg.panelSpecs()
	if len(specs) != 2 || specs[1].Name != "second" || specs[1].IdentityDir != wantIdentity || specs[1].Address != "second.example.test:9443" {
		t.Fatalf("加载出的面板 = %+v", specs)
	}
	// 身份目录及其上到 panels/ 的各层、以及里面的文件都交给了服务用户。
	for _, p := range []string{wantIdentity, filepath.Dir(wantIdentity), filepath.Dir(filepath.Dir(wantIdentity)), filepath.Join(wantIdentity, "key.pem")} {
		if !log.touched(p) {
			t.Fatalf("%s 没有交给 pandora 用户", p)
		}
	}
	if log.touched(cfg.stateDir()) {
		t.Fatal("动到了状态目录本身：它只该是 panels/ 以下的事")
	}
	info, err := os.Stat(filepath.Join(filepath.Dir(configPath), panelDropinDir, "second.json"))
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("抽屉文件不对：%v %v", info, err)
	}
	if !strings.Contains(out.String(), idOther) || !strings.Contains(out.String(), "systemctl restart") {
		t.Fatalf("输出缺 server id 或重启提示：%q", out.String())
	}
}

func TestAddPanelRefusesBeforeEnrollingWhenInvalid(t *testing.T) {
	cases := []struct {
		name  string
		extra string
		args  func(configPath string) []string
		mod   func(*addPanelDeps)
		want  string
	}{
		{name: "非 root", mod: func(d *addPanelDeps) { d.isRoot = func() bool { return false } }, want: "root"},
		{name: "没有 pandora 用户", mod: func(d *addPanelDeps) {
			d.serviceUser = func() (int, int, error) { return 0, 0, errors.New("unknown user") }
		}, want: "pandora"},
		{name: "名字保留", args: func(c string) []string {
			return []string{"--name", "main", "--panel", "x.test", "--ca-sha256", "sha256:x", "--token-stdin", "--config", c}
		}, want: "留给主面板"},
		{name: "名字已存在", extra: `,"panels":[{"name":"second","address":"old.example.test"}]`, want: "已经存在"},
		{name: "身份目录与主面板相同", args: func(c string) []string {
			return append(addPanelArgs(c), "--identity-dir", "/var/lib/pandora-native/identity")
		}, want: "身份目录相同"},
		{name: "缺必填项", args: func(c string) []string { return []string{"--name", "x", "--config", c} }, want: "必填"},
		{name: "多余参数", args: func(c string) []string { return append(addPanelArgs(c), "stray") }, want: "多余"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath, deps, _, enrolled := addPanelFixture(t, tc.extra)
			if tc.mod != nil {
				tc.mod(&deps)
			}
			args := addPanelArgs(configPath)
			if tc.args != nil {
				args = tc.args(configPath)
			}
			err := runAddPanel(args, strings.NewReader("tok\n"), &bytes.Buffer{}, deps)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v，期望含 %q", err, tc.want)
			}
			if len(*enrolled) != 0 {
				t.Fatal("参数不合格时不该去 enroll（令牌是一次性的，不能白白用掉）")
			}
		})
	}
}

// --help 说清面板之间互信：加进来的面板能动整机的防御与证书，只加信任的面板。只打印说明，不去 enroll。
func TestAddPanelHelpStatesPanelsTrustEachOther(t *testing.T) {
	configPath, deps, _, enrolled := addPanelFixture(t, "")
	var out bytes.Buffer
	if err := runAddPanel(append(addPanelArgs(configPath), "--help"), strings.NewReader("tok\n"), &out, deps); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"互信", "整机的防御规则与开关", "申请入站证书", "只加你信任的面板", "-token-file"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("--help 缺 %q：\n%s", want, out.String())
		}
	}
	if len(*enrolled) != 0 {
		t.Fatal("--help 不该去 enroll")
	}
}

func TestAddPanelRefusesExistingDropin(t *testing.T) {
	configPath, deps, _, enrolled := addPanelFixture(t, "")
	writePanelTestFile(t, filepath.Join(filepath.Dir(configPath), panelDropinDir, "second.json"), `{"address":"old.example.test"}`)
	err := runAddPanel(addPanelArgs(configPath), strings.NewReader("tok\n"), &bytes.Buffer{}, deps)
	if err == nil || !strings.Contains(err.Error(), "已经存在") {
		t.Fatalf("err = %v", err)
	}
	if len(*enrolled) != 0 {
		t.Fatal("抽屉文件已存在时不该去 enroll（令牌是一次性的，不能白白用掉）")
	}
}

// enroll 失败（令牌无效、面板连不上）时不留抽屉文件：下次启动不会带着一个没有身份的面板。
func TestAddPanelEnrollFailureLeavesNoDropin(t *testing.T) {
	configPath, deps, _, _ := addPanelFixture(t, "")
	deps.enroll = func(context.Context, panel.EnrollOptions) (*panel.Identity, error) {
		return nil, errors.New("token rejected")
	}
	err := runAddPanel(addPanelArgs(configPath), strings.NewReader("tok\n"), &bytes.Buffer{}, deps)
	if err == nil || !strings.Contains(err.Error(), "token rejected") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(configPath), panelDropinDir, "second.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("enroll 失败却留下了抽屉文件：%v", statErr)
	}
}

// 身份目录自己指定在别处时，只动它那一棵，不碰它的上级目录。
func TestAddPanelCustomIdentityDirOnlyChownsItself(t *testing.T) {
	configPath, deps, log, _ := addPanelFixture(t, "")
	custom := filepath.Join(t.TempDir(), "shared", "id-second")
	if err := runAddPanel(addPanelArgs(configPath, "--identity-dir", custom), strings.NewReader("tok\n"), &bytes.Buffer{}, deps); err != nil {
		t.Fatal(err)
	}
	if !log.touched(custom) {
		t.Fatal("自定义身份目录没有交给 pandora")
	}
	if log.touched(filepath.Dir(custom)) {
		t.Fatalf("动了自定义身份目录的上级 %s", filepath.Dir(custom))
	}
}
