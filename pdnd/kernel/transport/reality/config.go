package reality

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"github.com/aegispanel/nodeagent/kernel/base"
	"net"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/internal/confnum"
)

// ServerConfig is Pandora's protocol-level REALITY configuration. It
// intentionally contains no xray Instance, router, or statistics objects.
type ServerConfig struct {
	Dest        string
	ServerNames map[string]bool
	PrivateKey  []byte
	ShortIDs    map[[8]byte]bool
	MaxTimeDiff time.Duration
	Xver        byte
}

func ParseServerConfig(raw map[string]any) (ServerConfig, error) {
	var out ServerConfig
	out.Dest = strings.TrimSpace(base.StringValue(raw["dest"]))
	if out.Dest == "" {
		return out, fmt.Errorf("reality 需要 dest")
	}
	if _, _, err := net.SplitHostPort(out.Dest); err != nil {
		return out, fmt.Errorf("reality dest 必须是 host:port: %w", err)
	}
	names, err := base.StringList(raw["server_names"])
	if err != nil || len(names) == 0 {
		if err != nil {
			return out, fmt.Errorf("reality server_names: %w", err)
		}
		return out, fmt.Errorf("reality 至少需要一个 server_name")
	}
	out.ServerNames = make(map[string]bool, len(names))
	for _, name := range names {
		name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
		if name == "" || strings.ContainsAny(name, " /\\") {
			return out, fmt.Errorf("reality server_name %q 无效", name)
		}
		out.ServerNames[name] = true
	}
	privateKey, err := decodeKey(base.StringValue(raw["private_key"]))
	if err != nil {
		return out, fmt.Errorf("reality private_key: %w", err)
	}
	out.PrivateKey = privateKey
	shortIDs, err := parseShortIDs(raw["short_ids"])
	if err != nil {
		return out, err
	}
	out.ShortIDs = shortIDs
	if rawValue, ok := raw["max_time_diff"]; ok {
		out.MaxTimeDiff, err = parseDurationSeconds(rawValue)
		if err != nil {
			return out, fmt.Errorf("reality max_time_diff: %w", err)
		}
		if out.MaxTimeDiff > 10*time.Minute {
			return out, fmt.Errorf("reality max_time_diff 不能超过 10 分钟")
		}
	}
	if rawValue, ok := raw["xver"]; ok {
		xver, parseErr := parseRealityXver(rawValue)
		if parseErr != nil {
			return out, parseErr
		}
		out.Xver = xver
	}
	return out, nil
}

func parseRealityXver(value any) (byte, error) {
	if value == nil {
		return 0, nil
	}
	n, ok := confnum.Int64(value)
	if !ok || n < 0 || n > 2 {
		return 0, fmt.Errorf("reality xver 必须是 0、1 或 2")
	}
	return byte(n), nil
}

func decodeKey(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, fmt.Errorf("不能为空")
	}
	for _, encoding := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
		if decoded, err := encoding.DecodeString(value); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	return nil, fmt.Errorf("必须是 32 字节 base64url 私钥")
}

func parseShortIDs(v any) (map[[8]byte]bool, error) {
	values, err := base.StringList(v)
	if err != nil {
		return nil, fmt.Errorf("reality short_ids: %w", err)
	}
	if len(values) == 0 {
		values = []string{""}
	}
	out := make(map[[8]byte]bool, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if len(value) > 16 || len(value)%2 != 0 {
			return nil, fmt.Errorf("reality short_id %q 必须是不超过 16 位的偶数位十六进制", value)
		}
		decoded, err := hex.DecodeString(value)
		if err != nil {
			return nil, fmt.Errorf("reality short_id %q 不是十六进制", value)
		}
		var id [8]byte
		copy(id[:], decoded)
		out[id] = true
	}
	return out, nil
}

func parseDurationSeconds(v any) (time.Duration, error) {
	d, ok := confnum.Duration(v)
	if !ok {
		return 0, fmt.Errorf("必须是非负整数秒或 duration")
	}
	return d, nil
}
