package service

// 测试用的 fleet 装配与发布包夹具：在线升级、Hello 对账、服务器列表的升级视图都经真的 fleet 走。

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	fleetrepo "github.com/aegispanel/aegis/internal/module/fleet/repo"
	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// withFleet 装上真的 fleet，和 app 装配一样双向接好端口（fleet 经 node 读服务器事实与会话，node 经 fleet 管升级）。
func withFleet(svc *Service, r *fleetrepo.Repo, txm *tx.Manager, audit *auditsvc.Service) *fleetsvc.Service {
	f := fleetsvc.New(r, txm, audit)
	f.UseServers(svc)
	svc.UseFleet(f)
	return f
}

func writeDist(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for name, data := range files {
		if err := os.WriteFile(dir+"/"+name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func distSum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// validSig 是格式合法的签名文件；面板只核对格式，不验签（验签在节点端）。
func validSig() []byte {
	return []byte(`{"key_id":"0123456789abcdef","sig":"` + base64.StdEncoding.EncodeToString(make([]byte, 64)) + `"}`)
}

func twoArchManifest(amd64, arm64 []byte) []byte {
	doc := map[string]any{
		"schema":  1,
		"version": "v2026.10.21",
		"serial":  uint64(1792540800),
		"artifacts": map[string]map[string]string{
			"linux-amd64": {"file": fleetsvc.PdndArtifactAMD64, "sha256": distSum(amd64)},
			"linux-arm64": {"file": fleetsvc.PdndArtifactARM64, "sha256": distSum(arm64)},
		},
	}
	b, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return b
}
