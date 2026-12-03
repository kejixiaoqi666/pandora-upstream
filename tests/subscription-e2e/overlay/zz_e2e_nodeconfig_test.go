package service

// 由 tests/subscription-e2e/scripts/run.sh 经 `go test -overlay` 注入 service 包，不落仓库。
//
// 读 E2E_OUT/fixtures_index.json，对每个夹具调用 buildNodeConfigDoc，写出 node_config.json 与
// node_config_errors.json。这是面板经 gRPC 下发给节点的配置文档（协议字段经 KernelConfig 摊平，
// 加 server_port、protocol）；节点端原样当 InboundConfig.Raw。无路由层、无 ECH、无自签证书（都传 nil；
// cert_mode=self 的夹具会被拒，记进 node_config_errors.json）。
//
// 另给每个能打 Reality 专属 short_id 的夹具派生一条「经中转」的用例 <id>-relay-sid：节点按认专属 short_id 的服务器打标
// （markRealitySID），经 deliverableFromRows 派生只出中转的线路（relayRenderNode），再按固定凭据码换 short_id
// （render.WithSIDMark），派生出的线路原样写进夹具索引的 node 字段交给渲染 overlay；节点端配置沿用父夹具的。
// 这一步在渲染之前跑（run.sh 第 1 步的顺序）。
// 依赖 buildNodeConfigDoc、deliverableFromRows、repo.DeliveryNodeRow、markRealitySID、render.WithSIDMark
// （后两个自 ab31c39f「Reality 专属 short_id」起才有，更早的修前基点要临时去掉派生这一段）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

// e2eSIDMark 是 E2E 用的固定凭据码（真实环境按凭据 HMAC 派生，见 subscription/service 的 sidMarkFor）。
const e2eSIDMark = "e2e5a1d0"

func TestE2ENodeConfig(t *testing.T) {
	out := os.Getenv("E2E_OUT")
	if out == "" {
		t.Skip("E2E_OUT 未设置：这个测试只由 subscription-e2e 的 run.sh 调用")
	}
	indexPath := filepath.Join(out, "fixtures_index.json")
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	var index map[string]map[string]any
	if err := json.Unmarshal(raw, &index); err != nil {
		t.Fatal(err)
	}
	var fx map[string]struct {
		Type   string          `json:"type"`
		Port   int             `json:"port"`
		Config json.RawMessage `json:"config"`
		Kernel map[string]any  `json:"kernel"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(fx))
	for id := range fx {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	res := map[string]json.RawMessage{}
	errs := map[string]string{}
	relays := 0
	for _, id := range ids {
		f := fx[id]
		doc, err := buildNodeConfigDoc(uuid.New(), f.Type, f.Port, "127.0.0.1", string(f.Config), nil, nil, e2ePSK{}, nil)
		if err != nil {
			errs[id] = err.Error()
			continue
		}
		res[id] = json.RawMessage(doc.JSON)
		if !e2eSIDMarkable(f.Type, f.Kernel) {
			continue
		}
		rid := id + "-relay-sid"
		if _, dup := index[rid]; dup {
			t.Fatalf("派生用例与夹具重名: %s", rid)
		}
		rows := []repo.DeliveryNodeRow{{
			ID: uuid.New(), ServerID: uuid.New(), Name: id, NodeType: f.Type, Host: "landing.example.com", Port: f.Port,
			ProtocolConfig: string(f.Config), HeartbeatFresh: true, RelayOnly: true,
			Relays: []repo.DeliveryRelay{{Name: rid, Host: "node.example.com", Port: f.Port}},
		}}
		markRealitySID(rows, func(uuid.UUID) bool { return true })
		nodes, err := deliverableFromRows(rows, nil, time.Now(), time.UTC, e2ePSK{})
		if err != nil || len(nodes) != 1 {
			t.Fatalf("%s: 派生中转线路: %v（%d 条）", rid, err, len(nodes))
		}
		entry := map[string]any{}
		for k, v := range index[id] {
			entry[k] = v
		}
		entry["source"] = "relay"
		entry["relay_of"] = id
		entry["sid_mark"] = e2eSIDMark
		entry["node"] = render.WithSIDMark(nodes, e2eSIDMark)[0]
		index[rid] = entry
		res[rid] = res[id]
		relays++
	}
	b, err := json.MarshalIndent(index, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	e2eWriteNodeConfig(t, indexPath, b)
	b, err = json.MarshalIndent(res, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	e2eWriteNodeConfig(t, filepath.Join(out, "node_config.json"), b)
	b, err = json.MarshalIndent(errs, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	e2eWriteNodeConfig(t, filepath.Join(out, "node_config_errors.json"), b)
	t.Logf("下发配置 %d 个，被拒 %d 个，派生中转专属 short_id 用例 %d 个", len(res), len(errs), relays)
}

// e2eSIDMarkable 报告这个夹具的直连线路能否整份换成专属 short_id：渲染器认的 Reality 协议，且每个 short_id 都能接码
// （有接不了码的，按用户挑中的那一个可能是原值，E2E 就核对不了水印）。
func e2eSIDMarkable(typ string, kernel map[string]any) bool {
	if sec, _ := kernel["security"].(string); !strings.EqualFold(strings.TrimSpace(sec), "reality") {
		return false
	}
	marked := render.WithSIDMark([]render.Node{{Type: typ, RealitySIDMark: true, Config: kernel}}, e2eSIDMark)[0]
	sids, _ := marked.Config["short_ids"].([]any)
	if len(sids) == 0 {
		return false
	}
	for _, s := range sids {
		if str, _ := s.(string); !strings.HasSuffix(str, e2eSIDMark) {
			return false
		}
	}
	return true
}

func e2eWriteNodeConfig(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

// e2ePSK 是 E2E 用的固定 SS2022 服务端密钥：第 i 字节 = i+1，与渲染 overlay 的 e2eSS2022Password 同值，
// 这样订阅里的 iPSK 与下发给节点的对得上（真实环境由主密钥按节点 HKDF 派生）。
type e2ePSK struct{}

func (e2ePSK) Derive(_ string, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i + 1)
	}
	return b
}
