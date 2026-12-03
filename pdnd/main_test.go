package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aegispanel/nodeagent/panel"
)

const testConfig = `{"panel":{"address":"panel.example.test:9443"}}`

func TestDefaultConfigPathMatchesNativeReleaseService(t *testing.T) {
	if defaultConfigPath != "/etc/pandora-native/config.json" {
		t.Fatalf("default config path = %q", defaultConfigPath)
	}
}

// 身份目录缺省落在状态目录下：会话里续期要原地换证书，必须是服务可写的路径。
func TestConfigIdentityDirDefaultsToStateDirectory(t *testing.T) {
	cfg := loadTestConfig(t, testConfig)
	got := cfg.identityDir()
	if got != panel.DefaultIdentityDir {
		t.Fatalf("identity dir = %q, want %q", got, panel.DefaultIdentityDir)
	}
	// 写死字面量：缺省值改了要同步 release/pandora-native.service 的 StateDirectory
	if want := "/var/lib/pandora-native/identity"; panel.DefaultIdentityDir != want {
		t.Fatalf("DefaultIdentityDir = %q, want %q", panel.DefaultIdentityDir, want)
	}
}

func TestConfigIdentityDirOverride(t *testing.T) {
	cfg := loadTestConfig(t, `{"panel":{"address":"panel.example.test","identity_dir":"/srv/pandora/identity"}}`)
	if got := cfg.identityDir(); got != "/srv/pandora/identity" {
		t.Fatalf("identity dir = %q", got)
	}
}

func TestConfigRequiresPanelAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"panel":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err == nil {
		t.Fatal("panel.address 为空时应拒绝")
	}
}

// 未知字段（url、token、signed_required、nodes[]、native_only）留在配置里要报错，而不是被静默忽略。
func TestConfigRejectsRemovedFields(t *testing.T) {
	for _, body := range []string{
		`{"panel":{"address":"p.example.test","url":"https://p.example.test"}}`,
		`{"panel":{"address":"p.example.test","signed_required":true}}`,
		`{"panel":{"address":"p.example.test"},"nodes":[{"node_id":"n1","node_type":"vless","token":"t"}]}`,
		`{"native_only":true,"panel":{"address":"p.example.test"}}`,
	} {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadConfig(path); err == nil {
			t.Fatalf("应拒绝已删除的字段: %s", body)
		}
	}
}

// 令牌不进 argv：没有 --token 这个参数。
func TestEnrollRejectsTokenOnCommandLine(t *testing.T) {
	err := enrollCommand([]string{"--panel", "127.0.0.1:9443", "--ca-sha256", "sha256:" + strings.Repeat("0", 64), "--token", "secret"}, strings.NewReader(""))
	if err == nil {
		t.Fatal("--token 应被拒绝")
	}
}

func TestEnrollRequiresExactlyOneTokenSource(t *testing.T) {
	base := []string{"--panel", "127.0.0.1:9443", "--ca-sha256", "sha256:" + strings.Repeat("0", 64)}
	if err := enrollCommand(base, strings.NewReader("")); err == nil || !strings.Contains(err.Error(), "--token-file") {
		t.Fatalf("没有令牌来源时应报错，得 %v", err)
	}
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	both := append(append([]string{}, base...), "--token-file", file, "--token-stdin")
	if err := enrollCommand(both, strings.NewReader("t\n")); err == nil || !strings.Contains(err.Error(), "只能给一个") {
		t.Fatalf("两个来源同时给时应报错，得 %v", err)
	}
}

func TestReadToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("  abc123 \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readToken(file, false, nil); err != nil || got != "abc123" {
		t.Fatalf("token-file = %q, %v", got, err)
	}
	if got, err := readToken("", true, strings.NewReader("xyz\nignored\n")); err != nil || got != "xyz" {
		t.Fatalf("token-stdin = %q, %v", got, err)
	}
	if _, err := readToken("", true, strings.NewReader("\n")); err == nil {
		t.Fatal("空令牌应报错")
	}
}

func loadTestConfig(t *testing.T, body string) *config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// acme 段可选：不写用 LE 生产与 80 端口；写错形状要在启动时报错。
func TestConfigACMESection(t *testing.T) {
	cfg := loadTestConfig(t, `{"panel":{"address":"p.example.test"}}`)
	if cfg.ACME != (acmeConfig{}) {
		t.Fatalf("缺省 acme 段应为空：%+v", cfg.ACME)
	}
	cfg = loadTestConfig(t, `{"panel":{"address":"p.example.test"},"cache_dir":"/tmp/x",`+
		`"acme":{"directory_url":"https://ca.example.test/dir","http_port":5002,"ca_file":"/tmp/ca.pem"}}`)
	if cfg.ACME.DirectoryURL != "https://ca.example.test/dir" || cfg.ACME.HTTPPort != 5002 || cfg.ACME.CAFile != "/tmp/ca.pem" {
		t.Fatalf("acme 段 = %+v", cfg.ACME)
	}
	for _, body := range []string{
		`{"panel":{"address":"p.example.test"},"acme":{"directory_url":"http://ca.example.test/dir"}}`,
		`{"panel":{"address":"p.example.test"},"acme":{"directory_url":"ca.example.test"}}`,
		`{"panel":{"address":"p.example.test"},"acme":{"http_port":70000}}`,
		`{"panel":{"address":"p.example.test"},"acme":{"email":"a@example.test"}}`,
	} {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadConfig(path); err == nil {
			t.Fatalf("应拒绝：%s", body)
		}
	}
}

// ca_file 不是 PEM 时建证书管理失败；正常时落盘目录建在 <cache_dir>/acme。
func TestNewCertManagerCAFile(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(bad, []byte("not pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config{CacheDir: dir, ACME: acmeConfig{CAFile: bad}}
	if _, err := newCertManagerAt(cfg, slog.New(slog.DiscardHandler), filepath.Join(dir, "acme"), false); err == nil {
		t.Fatal("ca_file 不是 PEM 应报错")
	}
	cfg.ACME.CAFile = ""
	if _, err := newCertManagerAt(cfg, slog.New(slog.DiscardHandler), filepath.Join(dir, "acme"), false); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dir, "acme")); err != nil || !st.IsDir() {
		t.Fatalf("acme 目录没建：%v", err)
	}
}

// 安装脚本在接入之前跑 validate-install --config-only：不要单元与身份，配置里有这一版不认得的键就报出键名。
func TestValidateInstallConfigOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	write := func(body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(testConfig)
	if err := validateInstallCommand([]string{"--config-only", "--config", path}); err != nil {
		t.Fatalf("合规配置应通过（不要 --unit、没有身份目录）：%v", err)
	}
	if err := validateInstallCommand([]string{"--config", path}); err == nil {
		t.Fatal("不带 --config-only 时仍要 --unit")
	}
	write(`{"panel":{"address":"panel.example.test:9443"},"runtime":{"no_such_tuning_ms":300}}`)
	err := validateInstallCommand([]string{"--config-only", "--config", path})
	if err == nil || !strings.Contains(err.Error(), "no_such_tuning_ms") {
		t.Fatalf("不认得的键应拒绝并报出键名：%v", err)
	}
	// 主配置合规、同目录 panels.d/ 里的抽屉坏了：--config-only 同样要拒绝（安装脚本靠它在接入前查出抽屉）
	write(testConfig)
	if err := os.MkdirAll(filepath.Join(dir, panelDropinDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, panelDropinDir, "b.json"), []byte(`{"address":"b.example.test","identity":"/x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = validateInstallCommand([]string{"--config-only", "--config", path})
	if err == nil || !strings.Contains(err.Error(), "b.json") {
		t.Fatalf("panels.d 里坏了的抽屉应拒绝并报出文件名：%v", err)
	}
}
