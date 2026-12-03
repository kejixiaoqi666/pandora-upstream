package service

// 安装脚本里内核层防御（DEF-504）的部分：参数、与发布包单元逐行一致、defense.json 的改写、按需暂存与提交。
// 与 pdnd_install_script_test.go 一样，用 PANDORA_INSTALL_LIB_ONLY 只 source 函数、不要 root、不碰本机；
// 需要 root 的命令（install、chown）在被测 shell 里用函数桩替换。真 systemd 的安装、重装与卸载演练见 docs/node-defense/lab/installer-defense-e2e.sh。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 安装器写的内核层防御单元与发布包里的 pdnd/release/pandora-native-defense.* 逐行一致（顺序不计）。
func TestInstallScriptDefenseUnitsMatchPackaged(t *testing.T) {
	assertUnitsEqual(t, heredocBody(t, "DEFPATH"), packagedUnit(t, "pandora-native-defense.path"))
	assertUnitsEqual(t, heredocBody(t, "DEFTIMER"), packagedUnit(t, "pandora-native-defense.timer"))
	assertUnitsEqual(t, heredocBody(t, "DEFSERVICE"), packagedUnit(t, "pandora-native-defense.service"))
}

func TestInstallScriptDefenseContract(t *testing.T) {
	for _, want := range []string{
		`systemctl enable --now "${DEFENSE_UNIT}.path" "${DEFENSE_UNIT}.timer"`,
		"--uninstall-kernel-defense)",
		"--kernel-defense)",
		`nft delete table inet pandora_defense`,
		`install -d -o pandora -g pandora -m 0750 "$DEFENSE_DIR"`,
	} {
		if !strings.Contains(pdndInstallTemplate, want) {
			t.Errorf("脚本缺少 %q", want)
		}
	}
	// 助手不能被默认装上：只有显式参数或已经装过才进入 DEFENSE_WANTED
	i := strings.Index(pdndInstallTemplate, "pandora_defense_wanted() {")
	if i < 0 {
		t.Fatal("没有 pandora_defense_wanted")
	}
	body := pdndInstallTemplate[i : i+400]
	if !strings.Contains(body, `$KERNEL_DEFENSE -eq 1 || -f "${UNIT_DIR}/${DEFENSE_UNIT}.path"`) {
		t.Errorf("DEFENSE_WANTED 的条件被改了：%s", body)
	}
}

func TestInstallScriptDefenseArgs(t *testing.T) {
	bash := bashOrSkip(t)
	script := writeRenderedScript(t)
	env := []string{"PANDORA_INSTALL_DRY_RUN=1", "PANDORA_PANEL_URL="}
	full := []string{"--panel", validPanel, "--ca-sha256", validCA, "--token", validToken}
	cases := []struct {
		name     string
		args     []string
		wantCode int
		want     string
	}{
		{"缺省不装", full, 0, "kernel_defense=0"},
		{"显式打开", append(append([]string{}, full...), "--kernel-defense"), 0, "kernel_defense=1"},
		{"参数顺序无关", append([]string{"--kernel-defense"}, full...), 0, "kernel_defense=1"},
		{"卸载不需要面板参数", []string{"--uninstall-kernel-defense"}, 0, "dry run: uninstall-kernel-defense"},
		{"卸载带了面板参数也行（不用）", append(append([]string{}, full...), "--uninstall-kernel-defense"), 0, "dry run: uninstall-kernel-defense"},
		{"装与卸不能同时给", []string{"--kernel-defense", "--uninstall-kernel-defense"}, 2, ""},
		{"卸载加装也不行（顺序反过来）", []string{"--uninstall-kernel-defense", "--kernel-defense"}, 2, ""},
		{"打开但缺令牌", []string{"--panel", validPanel, "--ca-sha256", validCA, "--kernel-defense"}, 2, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, code := runScript(t, bash, script, env, tc.args...)
			if code != tc.wantCode {
				t.Fatalf("退出码 %d，期望 %d：\n%s", code, tc.wantCode, out)
			}
			if tc.want != "" && !strings.Contains(out, tc.want) {
				t.Fatalf("输出缺 %q：\n%s", tc.want, out)
			}
		})
	}
	// 帮助里写明两个参数
	out, code := runScript(t, bash, script, nil, "--help")
	if code != 0 || !strings.Contains(out, "--kernel-defense") || !strings.Contains(out, "--uninstall-kernel-defense") {
		t.Fatalf("帮助应写明新参数：%d\n%s", code, out)
	}
}

// defenseJSON 在临时配置目录里跑 pandora_set_kernel_fw，返回改写后的文件内容（没有文件返回 ""）与输出。
func defenseJSON(t *testing.T, bash, script, initial, want string) (content string, out string, existed bool) {
	t.Helper()
	dir := t.TempDir()
	f := filepath.Join(dir, "defense.json")
	if initial != "\x00" {
		if err := os.WriteFile(f, []byte(initial), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	out, code := runLib(t, bash, script, `chown() { :; }; pandora_set_kernel_fw `+want, []string{"PANDORA_CONFIG_DIR=" + dir})
	if code != 0 {
		t.Fatalf("pandora_set_kernel_fw %s 失败(%d)：%s", want, code, out)
	}
	data, err := os.ReadFile(f)
	if err != nil {
		if os.IsNotExist(err) {
			return "", out, false
		}
		t.Fatal(err)
	}
	if tmp, _ := filepath.Glob(filepath.Join(dir, "*.new")); len(tmp) != 0 {
		t.Fatalf("不该留临时文件：%v", tmp)
	}
	if st, err := os.Stat(f); err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("defense.json 应是 0640（root:pandora，节点只读）：%v %v", st, err)
	}
	return string(data), out, true
}

func TestInstallScriptSetKernelFW(t *testing.T) {
	bash := bashOrSkip(t)
	script := writeRenderedScript(t)
	const missing = "\x00"
	type kernelFW struct {
		Enabled bool `json:"enabled"`
	}
	parse := func(t *testing.T, s string) map[string]json.RawMessage {
		t.Helper()
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatalf("结果不是合法 JSON：%v\n%s", err, s)
		}
		return m
	}
	fw := func(t *testing.T, m map[string]json.RawMessage) kernelFW {
		t.Helper()
		var k kernelFW
		raw, ok := m["kernel_fw"]
		if !ok {
			t.Fatalf("没有 kernel_fw：%v", m)
		}
		if err := json.Unmarshal(raw, &k); err != nil {
			t.Fatal(err)
		}
		return k
	}

	t.Run("没有文件，打开：新建", func(t *testing.T) {
		got, _, existed := defenseJSON(t, bash, script, missing, "on")
		if !existed || !fw(t, parse(t, got)).Enabled {
			t.Fatalf("应新建并打开：%q", got)
		}
	})
	t.Run("没有文件，关闭：什么都不建", func(t *testing.T) {
		if _, _, existed := defenseJSON(t, bash, script, missing, "off"); existed {
			t.Fatal("关闭时不该凭空建文件")
		}
	})
	t.Run("空文件与空对象，打开", func(t *testing.T) {
		for _, initial := range []string{"", "  \n", "{}", "{ }\n", "{\n}\n"} {
			got, _, _ := defenseJSON(t, bash, script, initial, "on")
			m := parse(t, got)
			if len(m) != 1 || !fw(t, m).Enabled {
				t.Errorf("初始 %q：%q", initial, got)
			}
		}
	})
	t.Run("已有别的键，打开：保留原有内容", func(t *testing.T) {
		for _, initial := range []string{
			`{"mode":"monitor","levels":{"L4":"enforce"},"never_block":["203.0.113.0/24"]}`,
			"{\n  \"mode\": \"monitor\",\n  \"levels\": {\n    \"L4\": \"enforce\"\n  }\n}\n",
			`  {"mode":"enforce"}`,
		} {
			got, _, _ := defenseJSON(t, bash, script, initial, "on")
			m := parse(t, got)
			if !fw(t, m).Enabled || len(m) < 2 {
				t.Errorf("初始 %q：%q", initial, got)
			}
			var orig map[string]json.RawMessage
			if err := json.Unmarshal([]byte(initial), &orig); err != nil {
				t.Fatal(err)
			}
			for k, v := range orig {
				if string(m[k]) != string(v) {
					t.Errorf("键 %s 被改了：%s → %s", k, v, m[k])
				}
			}
		}
	})
	t.Run("重复打开：内容不变", func(t *testing.T) {
		first, _, _ := defenseJSON(t, bash, script, `{"mode":"monitor"}`, "on")
		second, _, _ := defenseJSON(t, bash, script, first, "on")
		if first != second {
			t.Fatalf("重复打开不该改内容：\n%q\n%q", first, second)
		}
		if strings.Count(second, "kernel_fw") != 1 {
			t.Fatalf("kernel_fw 只能出现一次：%q", second)
		}
	})
	t.Run("打开再关闭再打开", func(t *testing.T) {
		on, _, _ := defenseJSON(t, bash, script, `{"mode":"monitor"}`, "on")
		off, _, _ := defenseJSON(t, bash, script, on, "off")
		m := parse(t, off)
		if fw(t, m).Enabled || string(m["mode"]) != `"monitor"` {
			t.Fatalf("关闭后应 enabled=false 且保留 mode：%q", off)
		}
		again, _, _ := defenseJSON(t, bash, script, off, "on")
		if !fw(t, parse(t, again)).Enabled || strings.Count(again, "kernel_fw") != 1 {
			t.Fatalf("再次打开：%q", again)
		}
	})
	t.Run("管理员手写的 kernel_fw：不碰，只提示", func(t *testing.T) {
		for _, initial := range []string{
			"{\n  \"kernel_fw\": {\n    \"enabled\": false\n  }\n}\n",
			`{"kernel_fw":{"enabled":false,"extra":1}}`,
		} {
			got, out, _ := defenseJSON(t, bash, script, initial, "on")
			if got != initial {
				t.Errorf("手写的配置不该被改：%q → %q", initial, got)
			}
			if !strings.Contains(out, "手写的 kernel_fw") {
				t.Errorf("应提示手工修改：%s", out)
			}
		}
	})
	t.Run("管理员手写成已经打开：当作已打开", func(t *testing.T) {
		initial := "{\n  \"kernel_fw\": { \"enabled\": true }\n}\n"
		got, out, _ := defenseJSON(t, bash, script, initial, "on")
		if got != initial || strings.Contains(out, "手写") {
			t.Fatalf("已经是打开的，不该改也不该提示：%q %s", got, out)
		}
	})
	t.Run("关闭时没有 kernel_fw：不动文件", func(t *testing.T) {
		initial := `{"mode":"monitor"}`
		got, _, _ := defenseJSON(t, bash, script, initial, "off")
		if got != initial {
			t.Fatalf("没有 kernel_fw 时关闭不该改文件：%q", got)
		}
	})
}

// 助手单元只在显式给了参数或已经装过时才暂存、提交；默认安装不留任何内核层防御的痕迹。
func TestInstallScriptStagesDefenseOnlyWhenWanted(t *testing.T) {
	bash := bashOrSkip(t)
	script := writeRenderedScript(t)

	run := func(t *testing.T, pre func(unitDir string), vars string) (unitDir, installLog, out string) {
		t.Helper()
		root := t.TempDir()
		unitDir = filepath.Join(root, "units")
		cfgDir := filepath.Join(root, "etc")
		binDir := filepath.Join(root, "bin")
		for _, d := range []string{unitDir, cfgDir, binDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if pre != nil {
			pre(unitDir)
		}
		installLog = filepath.Join(root, "install.log")
		snippet := `
install() { echo "install $*" >> "$INSTALL_LOG"; }
chown() { :; }
` + vars + `
PANEL_ADDR=` + validPanel + `
pandora_defense_wanted
echo "wanted=$DEFENSE_WANTED"
pandora_stage_config
pandora_prepare_files
touch "${INSTALL_DIR}/${SERVICE}.new"
pandora_commit_files
`
		out, code := runLib(t, bash, script, snippet, []string{
			"PANDORA_UNIT_DIR=" + unitDir, "PANDORA_CONFIG_DIR=" + cfgDir, "PANDORA_INSTALL_DIR=" + binDir, "INSTALL_LOG=" + installLog,
		})
		if code != 0 {
			t.Fatalf("暂存与提交失败(%d)：%s", code, out)
		}
		data, _ := os.ReadFile(installLog)
		return unitDir, string(data), out
	}
	defenseFiles := func(unitDir string) []string {
		var got []string
		for _, n := range []string{"path", "timer", "service"} {
			for _, suffix := range []string{"", ".new"} {
				if _, err := os.Stat(filepath.Join(unitDir, "pandora-native-defense."+n+suffix)); err == nil {
					got = append(got, "pandora-native-defense."+n+suffix)
				}
			}
		}
		return got
	}

	t.Run("缺省：什么都不留", func(t *testing.T) {
		unitDir, log, out := run(t, nil, "")
		if !strings.Contains(out, "wanted=0") {
			t.Fatalf("缺省不该要内核层防御：%s", out)
		}
		if got := defenseFiles(unitDir); len(got) != 0 {
			t.Fatalf("不该有内核层防御的单元：%v", got)
		}
		if strings.Contains(log, "defense") {
			t.Fatalf("不该建规则目录：%s", log)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(unitDir), "etc", "defense.json")); err == nil {
			t.Fatal("缺省不该写 defense.json")
		}
	})
	t.Run("显式打开：装三个单元、建规则目录、打开 kernel_fw", func(t *testing.T) {
		unitDir, log, out := run(t, nil, "KERNEL_DEFENSE=1")
		if !strings.Contains(out, "wanted=1") {
			t.Fatalf("应要内核层防御：%s", out)
		}
		got := defenseFiles(unitDir)
		want := []string{"pandora-native-defense.path", "pandora-native-defense.timer", "pandora-native-defense.service"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("提交后应是三个正式单元、没有 .new：%v", got)
		}
		if !strings.Contains(log, "install -d -o pandora -g pandora -m 0750 /var/lib/pandora-native/defense") {
			t.Fatalf("规则目录应归 pandora、0750：%s", log)
		}
		data, err := os.ReadFile(filepath.Join(filepath.Dir(unitDir), "etc", "defense.json"))
		if err != nil || !strings.Contains(string(data), `"kernel_fw":{"enabled":true}`) {
			t.Fatalf("应打开 kernel_fw：%v %q", err, data)
		}
		mode, err := os.Stat(filepath.Join(unitDir, "pandora-native-defense.service"))
		if err != nil || mode.Mode().Perm() != 0o644 {
			t.Fatalf("单元权限应是 0644：%v %v", err, mode)
		}
	})
	t.Run("已经装过：重装刷新单元，但不改 defense.json", func(t *testing.T) {
		unitDir, _, out := run(t, func(unitDir string) {
			if err := os.WriteFile(filepath.Join(unitDir, "pandora-native-defense.path"), []byte("[Unit]\nDescription=old\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "")
		if !strings.Contains(out, "wanted=1") {
			t.Fatalf("已装过应继续要：%s", out)
		}
		data, err := os.ReadFile(filepath.Join(unitDir, "pandora-native-defense.path"))
		if err != nil || strings.Contains(string(data), "old") || !strings.Contains(string(data), "PathChanged=/var/lib/pandora-native/defense/rules.json") {
			t.Fatalf("单元应被刷新成当前版本：%v\n%s", err, data)
		}
		if got := defenseFiles(unitDir); len(got) != 3 {
			t.Fatalf("三个单元都应在：%v", got)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(unitDir), "etc", "defense.json")); err == nil {
			t.Fatal("没带 --kernel-defense 的重装不该碰 defense.json")
		}
	})
}

// 要开内核层防御却没有 nft：必须在 preflight 里就拒绝（早于下载与接入面板——接入会消耗一次性令牌）。
func TestInstallScriptPreflightNeedsNftForKernelDefense(t *testing.T) {
	start := strings.Index(pdndInstallTemplate, "pandora_preflight() {")
	if start < 0 {
		t.Fatal("没有 pandora_preflight")
	}
	end := strings.Index(pdndInstallTemplate[start:], "\n}\n")
	body := pdndInstallTemplate[start : start+end]
	if !strings.Contains(body, `if [[ $KERNEL_DEFENSE -eq 1 ]]; then`) || !strings.Contains(body, `command -v nft >/dev/null || die`) {
		t.Fatalf("preflight 里应有「开了内核层防御就必须有 nft」的检查：\n%s", body)
	}
	mainStart := strings.Index(pdndInstallTemplate, "main() {")
	mainBody := pdndInstallTemplate[mainStart:]
	if strings.Index(mainBody, "pandora_preflight") > strings.Index(mainBody, "pandora_enroll") {
		t.Fatal("preflight 必须先于接入面板")
	}
}
