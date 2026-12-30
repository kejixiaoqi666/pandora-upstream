package v6core

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/aegispanel/nodeagent/core"
)

const (
	// MaxWorkers 是单个 V6 入站子进程允许的最大 worker 数量。
	MaxWorkers = 64
	// EnvV6Workers 控制 V6 多核 worker 数的环境变量名。
	EnvV6Workers = "PANDORA_V6_WORKERS"
	// EnvV6PinWorkers 控制 V6 多核 worker 是否绑核的环境变量名。
	EnvV6PinWorkers = "PANDORA_V6_PIN_WORKERS"
)

// WorkersConfig 表示解析后的 V6 多核 worker 配置。
type WorkersConfig struct {
	Mode          string // "default", "auto", "fixed"
	Requested     int    // Mode=="fixed" 为 1..64；default 为 1；auto 为 0
	Raw           string // 原始配置展示值
	PinWorkers    bool
	PinWorkersSet bool
}

// WorkerDecision 描述单个入站启动前计算出的多核决策结果。
type WorkerDecision struct {
	Requested       string // "default" / "auto" / "<N>"
	Effective       int    // >= 1
	PinWorkers      bool   // 仅 Effective > 1 时可为 true
	NumCPU          int    // 探测核数 >= 1
	FallbackReason  string // 为空表示已启用多核；非空为精确原因码
	MultiWorkerNote string // 可选补充说明（如 clamped_to_cpu）
}

// ParseWorkersSpec 解析并校验 V6 worker 规格字符串（空串、"auto" 或十进制整数 1..64）。
func ParseWorkersSpec(raw string) (WorkersConfig, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return WorkersConfig{Mode: "default", Requested: 1, Raw: "default"}, nil
	}
	if strings.EqualFold(trimmed, "auto") {
		return WorkersConfig{Mode: "auto", Requested: 0, Raw: "auto"}, nil
	}
	if !isASCIIDigits(trimmed) {
		return WorkersConfig{}, fmt.Errorf("invalid v6 workers value %q: expected empty, \"auto\", or integer 1..%d", raw, MaxWorkers)
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 1 || n > MaxWorkers {
		return WorkersConfig{}, fmt.Errorf("invalid v6 workers value %q: must be between 1 and %d", raw, MaxWorkers)
	}
	return WorkersConfig{Mode: "fixed", Requested: n, Raw: strconv.Itoa(n)}, nil
}

// ResolveWorkersEnv 按 CLI > 环境变量 > 配置文件 > 默认值 解析 V6 多核配置并校验。
func ResolveWorkersEnv(cfgWorkers string, cfgPin *bool, cliWorkers string, cliPin *bool) (workers string, pin bool, pinSet bool, err error) {
	selected := ""
	source := "config"
	switch {
	case strings.TrimSpace(cliWorkers) != "":
		selected = cliWorkers
		source = "flag"
	case strings.TrimSpace(os.Getenv(EnvV6Workers)) != "":
		selected = os.Getenv(EnvV6Workers)
		source = EnvV6Workers
	case strings.TrimSpace(cfgWorkers) != "":
		selected = cfgWorkers
		source = "v6_workers"
	}
	if selected != "" {
		parsed, parseErr := ParseWorkersSpec(selected)
		if parseErr != nil {
			return "", false, false, fmt.Errorf("%s: %w", source, parseErr)
		}
		if parsed.Mode != "default" {
			workers = parsed.Raw
		}
	}

	switch {
	case cliPin != nil:
		pin, pinSet = *cliPin, true
	case strings.TrimSpace(os.Getenv(EnvV6PinWorkers)) != "":
		rawPin := os.Getenv(EnvV6PinWorkers)
		parsedPin, ok := parseBoolToken(rawPin)
		if !ok {
			return "", false, false, fmt.Errorf("%s: invalid boolean value %q", EnvV6PinWorkers, rawPin)
		}
		pin, pinSet = parsedPin, true
	case cfgPin != nil:
		pin, pinSet = *cfgPin, true
	}
	return workers, pin, pinSet, nil
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseBoolToken(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

// strictUserLimitReason 返回导致多核必须回退单核的用户级限制原因码。
// V6 内核的 device_limit 与 limits（speed_kbps/conns）均为进程内静态表，不跨 worker 共享；
// 优先级保持 device_limit > speed_limit > conn_limit，兼容既有原因码。
func strictUserLimitReason(users []core.User) string {
	var hasSpeed, hasConn bool
	for _, u := range users {
		if u.DeviceLimit > 0 {
			return "device_limit_per_worker_not_shared"
		}
		if u.SpeedLimit > 0 {
			hasSpeed = true
		}
		if u.ConnLimit > 0 {
			hasConn = true
		}
	}
	if hasSpeed {
		return "speed_limit_per_worker_not_shared"
	}
	if hasConn {
		return "conn_limit_per_worker_not_shared"
	}
	return ""
}

func decideWorkers(spec *TranslatedInbound, users []core.User, cfg WorkersConfig, numCPU int) WorkerDecision {
	if numCPU < 1 {
		numCPU = 1
	}
	requested := strings.TrimSpace(cfg.Raw)
	if requested == "" {
		switch cfg.Mode {
		case "", "default":
			requested = "default"
		case "auto":
			requested = "auto"
		default:
			requested = strconv.Itoa(cfg.Requested)
		}
	}
	if cfg.Mode == "" || cfg.Mode == "default" {
		return WorkerDecision{
			Requested:      "default",
			Effective:      1,
			NumCPU:         numCPU,
			FallbackReason: "default_conservative",
		}
	}
	if cfg.Mode == "fixed" && cfg.Requested <= 1 {
		return WorkerDecision{
			Requested:      "1",
			Effective:      1,
			NumCPU:         numCPU,
			FallbackReason: "configured_single",
		}
	}
	want := cfg.Requested
	if cfg.Mode == "auto" {
		want = minInt(numCPU, MaxWorkers)
	}
	if numCPU <= 1 {
		return WorkerDecision{
			Requested:      requested,
			Effective:      1,
			NumCPU:         numCPU,
			FallbackReason: "single_cpu",
		}
	}
	if reason := checkMultiWorkerSupport(spec); reason != "" {
		return WorkerDecision{
			Requested:      requested,
			Effective:      1,
			NumCPU:         numCPU,
			FallbackReason: reason,
		}
	}
	if reason := strictUserLimitReason(users); reason != "" {
		return WorkerDecision{
			Requested:      requested,
			Effective:      1,
			NumCPU:         numCPU,
			FallbackReason: reason,
		}
	}

	effective := want
	if effective > MaxWorkers {
		effective = MaxWorkers
	}
	var notes []string
	if effective > numCPU {
		effective = numCPU
		notes = append(notes, "clamped_to_cpu")
	}
	if effective <= 1 {
		return WorkerDecision{
			Requested:      requested,
			Effective:      1,
			NumCPU:         numCPU,
			FallbackReason: "single_cpu",
		}
	}
	pin := true
	if cfg.PinWorkersSet {
		pin = cfg.PinWorkers
	}
	return WorkerDecision{
		Requested:       requested,
		Effective:       effective,
		PinWorkers:      pin,
		NumCPU:          numCPU,
		MultiWorkerNote: strings.Join(notes, ","),
	}
}

func checkMultiWorkerSupport(spec *TranslatedInbound) string {
	if spec == nil {
		return "protocol_unsupported"
	}
	flags := collectFlagSet(spec)
	proto := strings.ToLower(strings.TrimSpace(spec.Protocol))
	switch proto {
	case "fless":
		if flags["--fless-asymmetric"] {
			return "fless_asymmetric_unsupported"
		}
		return ""
	case "vless":
		if hasFlagValue(spec.Args, "--proto", "reality-router") ||
			hasFlagValue(spec.Args, "--proto", "vless-grpc") ||
			hasFlagValue(spec.Args, "--proto", "vless-xhttp") {
			return "protocol_unsupported"
		}
		hasPrivKey := hasRealityPrivateKey(spec)
		if flags["--reality-mode"] {
			if hasPrivKey {
				return ""
			}
			return "protocol_unsupported"
		}
		if hasPrivKey || hasFlagValue(spec.Args, "--tls13-mode", "vless") {
			return ""
		}
		return "protocol_unsupported"
	case "anytls":
		if hasFlagValue(spec.Args, "--tls13-mode", "anytls") {
			return ""
		}
		return "protocol_unsupported"
	case "trojan":
		if hasFlagValue(spec.Args, "--tls13-mode", "trojan") {
			return ""
		}
		return "protocol_unsupported"
	case "naive":
		if hasFlagValue(spec.Args, "--proto", "naive") {
			return ""
		}
		return "protocol_unsupported"
	case "hysteria2", "hy3", "tuic":
		if flags["--quic-retry"] {
			return "quic_retry_unsupported"
		}
		if flags["--hy2-obfs-file"] || flags["--hy3-obfs-file"] || flags["--hy3-obfs2-file"] ||
			flags["--hy3-obfs2"] || flags["--hy3-weaknet"] || flags["--hy3-tcp-fallback"] {
			return "quic_obfs_or_ext_unsupported"
		}
		if hasPositiveIntFlag(spec.Args, "--hy2-up-mbps") || hasPositiveIntFlag(spec.Args, "--hy2-down-mbps") {
			return "hy2_directional_bandwidth_limit"
		}
		return ""
	case "shadowsocks", "ss2022":
		method := strings.ToLower(strings.TrimSpace(spec.SS2022Method))
		if method == "" {
			method = strings.ToLower(strings.TrimSpace(findFlagValue(spec.Args, "--ss-method")))
		}
		if spec.UsersProto == UsersProtoSSClassicAES128 ||
			method == "aes-128-gcm" ||
			method == "aes-256-gcm" ||
			method == "chacha20-ietf-poly1305" {
			return "ss_classic_single_worker"
		}
		if flags["--shadowtls-password-file"] || flags["--shadowtls-handshake"] {
			return "protocol_unsupported"
		}
		if flags["--udp"] {
			return "ss2022_udp_unsupported"
		}
		if method == "2022-blake3-aes-128-gcm" || method == "2022-blake3-aes-256-gcm" {
			return ""
		}
		return "protocol_unsupported"
	case "vmess", "vmess-ws":
		// V6 --proto vmess 当前不允许 --workers > 1，显式回退单核。
		return "protocol_unsupported"
	case "shadowtls":
		// ShadowTLS v3 防重放状态在进程内局部维护，显式强制单核。
		return "protocol_unsupported"
	case "socks", "socks5":
		if hasFlagValue(spec.Args, "--proto", "socks5") {
			return ""
		}
		return "protocol_unsupported"
	case "http", "http-connect":
		if hasFlagValue(spec.Args, "--proto", "http-connect") {
			return ""
		}
		return "protocol_unsupported"
	case "juicity":
		// V6 --proto juicity 显式回退单核。
		return "protocol_unsupported"
	case "tsubasa":
		// V6 --proto tsubasa 当前仅支持单进程模式，显式回退单核。
		return "protocol_unsupported"
	default:
		return "protocol_unsupported"
	}
}

func collectFlagSet(spec *TranslatedInbound) map[string]bool {
	flags := make(map[string]bool, len(spec.Args)+len(spec.SecretFiles))
	for _, arg := range spec.Args {
		if !strings.HasPrefix(arg, "--") {
			continue
		}
		name, _, _ := strings.Cut(arg, "=")
		flags[name] = true
	}
	for _, sf := range spec.SecretFiles {
		name, _, _ := strings.Cut(strings.TrimSpace(sf.Flag), "=")
		if name != "" {
			flags[name] = true
		}
	}
	return flags
}

// hasRealityPrivateKey 判断 VLESS 入站是否显式配置了 Reality 私钥参数或私钥秘密文件。
func hasRealityPrivateKey(spec *TranslatedInbound) bool {
	for _, flag := range []string{"--reality-private-key-file", "--reality-private-key"} {
		if v := findFlagValue(spec.Args, flag); v != "" && !strings.HasPrefix(v, "--") {
			return true
		}
	}
	for _, sf := range spec.SecretFiles {
		name, _, _ := strings.Cut(strings.TrimSpace(sf.Flag), "=")
		if name == "--reality-private-key-file" || name == "--reality-private-key" {
			return true
		}
	}
	return false
}

func hasFlagValue(args []string, flag, value string) bool {
	prefix := flag + "="
	for i := 0; i < len(args); i++ {
		if args[i] == flag && i+1 < len(args) && args[i+1] == value {
			return true
		}
		if strings.HasPrefix(args[i], prefix) && strings.TrimPrefix(args[i], prefix) == value {
			return true
		}
	}
	return false
}

func findFlagValue(args []string, flag string) string {
	prefix := flag + "="
	for i := 0; i < len(args); i++ {
		if args[i] == flag && i+1 < len(args) {
			return strings.TrimSpace(args[i+1])
		}
		if strings.HasPrefix(args[i], prefix) {
			return strings.TrimSpace(strings.TrimPrefix(args[i], prefix))
		}
	}
	return ""
}

func hasPositiveIntFlag(args []string, flag string) bool {
	prefix := flag + "="
	for i := 0; i < len(args); i++ {
		var raw string
		switch {
		case args[i] == flag && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--"):
			raw = args[i+1]
			i++
		case strings.HasPrefix(args[i], prefix):
			raw = strings.TrimPrefix(args[i], prefix)
		default:
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && n > 0 {
			return true
		}
	}
	return false
}

func appendWorkerArgs(args []string, decision WorkerDecision) []string {
	if decision.Effective <= 1 {
		return args
	}
	out := append([]string(nil), args...)
	out = append(out, "--workers", strconv.Itoa(decision.Effective))
	if decision.PinWorkers {
		out = append(out, "--pin-workers")
	}
	return out
}
