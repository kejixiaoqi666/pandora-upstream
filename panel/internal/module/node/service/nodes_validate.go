package service

// 节点输入校验的纯函数。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	nodeNameMax        = 64
	nodeDisplayMax     = 64
	nodeHostMax        = 255
	nodeReasonMax      = 500
	nodeNulMessage     = "不能包含空字符"
	nodeRowVersionHint = "必须提供正整数版本号"
)

// nodeRateMax 是流量倍率的上限（numeric(6,2)）。
var nodeRateMax = decimal.RequireFromString("9999.99")

// nodeValidateName 规整并校验节点名称：1–64 个字符、不含 NUL。
func nodeValidateName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if strings.ContainsRune(name, 0) {
		return "", inventoryInvalid("name", nodeNulMessage)
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > nodeNameMax {
		return "", inventoryInvalid("name", "名称必须为 1 到 64 个字符")
	}
	return name, nil
}

// nodeValidateDisplay 规整并校验展示名：空返回 nil。
func nodeValidateDisplay(raw string) (*string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil, nil
	}
	if strings.ContainsRune(v, 0) {
		return nil, inventoryInvalid("display_name", nodeNulMessage)
	}
	if utf8.RuneCountInString(v) > nodeDisplayMax {
		return nil, inventoryInvalid("display_name", "最多 64 个字符")
	}
	return &v, nil
}

// nodeNormalizeCountry 把国家代码规整成两位大写字母；空返回 nil。
func nodeNormalizeCountry(raw string) (*string, error) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return nil, nil
	}
	if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		return nil, inventoryInvalid("country_code", "必须是两位字母国家代码")
	}
	return &code, nil
}

// nodeValidHost 报告 host 是不是 IP 字面量或 ASCII 主机名。
func nodeValidHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

// nodeCheckRate 校验流量倍率：0 ≤ r ≤ 9999.99，最多两位小数。0 表示不计量（迁移 00018）。
func nodeCheckRate(r decimal.Decimal) error {
	if r.IsNegative() || r.GreaterThan(nodeRateMax) || !r.Equal(r.Round(2)) {
		return inventoryInvalid("traffic_rate", "必须是 0 到 9999.99 之间、最多两位小数的数")
	}
	return nil
}

// nodeEndpointNeed 是一次协议写入对地址、端口的要求：在役节点要地址，绑了服务器的节点要端口；
// 不要求时可以留空（0 / ""），给了就照常校验。
type nodeEndpointNeed struct{ Host, Port bool }

// nodeValidateProtocol 校验一次完整的协议写入（地址、端口、类型、配置体），返回 schema 版本。raw 为空当作 {}。
func nodeValidateProtocol(nodeType, host string, port int, raw json.RawMessage, need nodeEndpointNeed) (int, error) {
	host = strings.TrimSpace(host)
	switch {
	case host == "":
		if need.Host {
			return 0, inventoryInvalid("server_host", "必填：上线前要填对外地址")
		}
	case len(host) > nodeHostMax || !nodeValidHost(host):
		return 0, inventoryInvalid("server_host", "必须是有效的 IP 或 ASCII 主机名")
	}
	if port == 0 {
		if need.Port {
			return 0, inventoryInvalid("server_port", "绑定了服务器就要填端口（1 到 65535）")
		}
	} else if port < 1 || port > 65535 {
		return 0, inventoryInvalid("server_port", "端口必须在 1 到 65535 之间")
	}
	if protocol.CanonicalType(nodeType) == "" {
		return 0, inventoryInvalid("node_type", "必填：请选择协议类型")
	}
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	version, fields := protocol.Validate(nodeType, port, raw)
	// 端口留空时 protocol 包的端口范围检查不适用，绑定时再校验端口。
	if port == 0 {
		delete(fields, "server_port")
	}
	if len(fields) > 0 {
		return 0, errs.Invalid(fields)
	}
	// 自动申请证书的名字取 SNI 或连接地址，要能被 Let's Encrypt 签发，保存时就拦住内网 IP、单段名字。
	if f := protocol.ValidateCertIdentity(nodeType, host, raw); len(f) > 0 {
		return 0, errs.Invalid(f)
	}
	if version <= 0 {
		return 0, inventoryInvalid("node_type", "不支持的协议类型")
	}
	return version, nil
}

// nodeSameJSON 报告两段 JSON 语义上是否相同（数字按原文比较，键序无关）。
func nodeSameJSON(a, b []byte) bool {
	decode := func(raw []byte) (any, bool) {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			return nil, false
		}
		return v, true
	}
	va, okA := decode(a)
	vb, okB := decode(b)
	return okA && okB && reflect.DeepEqual(va, vb)
}

// nodeProtocolReady 报告节点的协议是否配齐（能上线的前提，与 nodes_active_shape 同口径）。
func nodeProtocolReady(n model.Node) bool {
	return n.NodeType != nil && n.ServerHost != nil && n.ServerPort != nil && n.ProtocolSchemaVersion > 0
}

// nodeStr 取可空文本，nil 为空串。
func nodeStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// nodeInt 取可空整数，nil 为 0。
func nodeInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// nodeValidateReason 规整并校验操作原因（迁移、退役、删除、批量改状态）：最多 500 字、不含 NUL。
func nodeValidateReason(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if strings.ContainsRune(v, 0) {
		return "", inventoryInvalid("reason", nodeNulMessage)
	}
	if utf8.RuneCountInString(v) > nodeReasonMax {
		return "", inventoryInvalid("reason", "最多 500 个字符")
	}
	return v, nil
}

// nodeMaxPools 是一个节点最多属于的权限组数。
const nodeMaxPools = 64

// nodeLockPools 以 FOR SHARE 锁住要划入的池（按 id 升序加锁，避免并发互等）：去重排序后返回；空列表通过；
// 超过 nodeMaxPools 个、重复以外的非法 id、不存在或已停用都回 422 pool_ids。
func (s *Service) nodeLockPools(ctx context.Context, poolIDs []uuid.UUID) ([]uuid.UUID, error) {
	ids := dedupeUUIDs(poolIDs)
	if len(ids) == 0 {
		return []uuid.UUID{}, nil
	}
	if len(ids) > nodeMaxPools {
		return nil, inventoryInvalid("pool_ids", fmt.Sprintf("一个节点最多属于 %d 个权限组", nodeMaxPools))
	}
	locked, err := s.repo.LockAssignablePools(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(locked) != len(ids) {
		return nil, inventoryInvalid("pool_ids", "包含不存在或已停用的权限组")
	}
	return ids, nil
}

// nodeSamePools 报告两组权限组 id 是否相同（都按 id 升序、已去重）。
func nodeSamePools(a, b []uuid.UUID) bool {
	return slices.Equal(a, b)
}

// nodePoolIDs 把读出的归属转成永不为 nil 的切片。
func nodePoolIDs(l []uuid.UUID) []uuid.UUID {
	if len(l) == 0 {
		return []uuid.UUID{}
	}
	return slices.Clone(l)
}

// nodeOpt 把空串转成 nil。
func nodeOpt(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}
