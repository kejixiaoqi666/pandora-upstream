package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	nativekernel "github.com/aegispanel/nodeagent/kernel"
	"github.com/aegispanel/nodeagent/panel"
)

func buildPDNDForCapabilitiesTest(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("找不到 go 命令: %v", err)
	}
	binName := "pdnd-cap-test"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	out := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command(goBin, "build", "-o", out, ".")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("构建 pdnd 测试二进制失败: %v\n%s", err, output)
	}
	return out
}

func runCapabilitiesCommand(t *testing.T, bin string, envV6 string, args ...string) []byte {
	t.Helper()
	cmdArgs := append([]string{"-capabilities"}, args...)
	cmd := exec.Command(bin, cmdArgs...)
	// 清空继承的 PANDORA_V6_BIN，避免调用环境污染测试结果。
	env := make([]string, 0, len(os.Environ())+1)
	prefix := EnvV6Bin + "="
	for _, kv := range os.Environ() {
		if len(kv) >= len(prefix) && kv[:len(prefix)] == prefix {
			continue
		}
		env = append(env, kv)
	}
	if envV6 != "" {
		env = append(env, prefix+envV6)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("执行 %v 失败: %v\nstderr=%s", cmdArgs, err, stderr.String())
	}
	return stdout.Bytes()
}

func TestCapabilitiesNativeAndV6Modes(t *testing.T) {
	bin := buildPDNDForCapabilitiesTest(t)

	expectedV6Protocols := []string{
		"vless", "vmess", "trojan", "shadowsocks", "hysteria2", "tuic",
		"anytls", "socks", "http", "naive", "shadowtls", "mieru",
		"juicity", "hy3", "fless", "fraw", "tsubasa",
	}

	assertNative := func(t *testing.T, raw []byte) {
		t.Helper()
		var got nativekernel.NativeCapabilityReport
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("解析 NativeCore 能力 JSON 失败: %v\nraw=%s", err, raw)
		}
		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rawMap); err != nil {
			t.Fatal(err)
		}
		if _, hasFeatures := rawMap["features"]; hasFeatures {
			t.Fatalf("非 V6 模式不应新增 features 字段: %s", raw)
		}
		want := nativekernel.BuildNativeCapabilityReport()
		wantRaw, err := json.MarshalIndent(want, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if string(bytes.TrimSpace(raw)) != string(bytes.TrimSpace(wantRaw)) {
			t.Fatalf("非 V6 模式输出与 NativeCore 基线不一致:\n got:\n%s\nwant:\n%s", raw, wantRaw)
		}
	}

	assertV6 := func(t *testing.T, raw []byte) {
		t.Helper()
		var got struct {
			Kernel       string                    `json:"kernel"`
			Features     []string                  `json:"features"`
			Capabilities []nativekernel.Capability `json:"capabilities"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("解析 V6 能力 JSON 失败: %v\nraw=%s", err, raw)
		}
		if got.Kernel != "rattle-v6" {
			t.Fatalf("kernel=%q want %q", got.Kernel, "rattle-v6")
		}
		if !slices.Equal(got.Features, v6SessionFeatures(nil)) {
			t.Fatalf("features=%v want %v", got.Features, v6SessionFeatures(nil))
		}
		for _, unsupported := range []string{
			panel.FeatureFrawMedia,
			panel.FeatureBandwidthLimit,
			panel.FeatureConnLimit,
			panel.FeatureSniff,
			panel.FeatureRuleSets,
			panel.FeatureOutboundGroup,
			panel.FeatureUpgrade,
		} {
			if slices.Contains(got.Features, unsupported) {
				t.Fatalf("V6 能力不应宣称不支持的特性 %q", unsupported)
			}
		}
		gotProtos := make([]string, 0, len(got.Capabilities))
		for _, c := range got.Capabilities {
			if c.Status != "supported" {
				t.Fatalf("V6 协议 %q status=%q want supported", c.Protocol, c.Status)
			}
			gotProtos = append(gotProtos, c.Protocol)
		}
		if !slices.Equal(gotProtos, expectedV6Protocols) {
			t.Fatalf("V6 协议列表=%v want %v", gotProtos, expectedV6Protocols)
		}
	}

	t.Run("default_native_unchanged", func(t *testing.T) {
		assertNative(t, runCapabilitiesCommand(t, bin, ""))
	})
	t.Run("blank_flag_and_env_stay_native", func(t *testing.T) {
		assertNative(t, runCapabilitiesCommand(t, bin, "   ", "-v6-bin", "  "))
	})
	t.Run("v6_via_cli_flag", func(t *testing.T) {
		assertV6(t, runCapabilitiesCommand(t, bin, "", "-v6-bin", "/nonexistent/rn_server_bin"))
	})
	t.Run("v6_via_env", func(t *testing.T) {
		assertV6(t, runCapabilitiesCommand(t, bin, "/nonexistent/rn_server_bin"))
	})
}
