package render

import (
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
)

// 向量与 pdnd 的 chaincred_test.go 相同；改算法要两边一起改。
const (
	chainTestUser  = "11111111-2222-3333-4444-555555555555"
	chainTestUser2 = "66666666-7777-8888-9999-000000000000"
	chainTestGroup = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
)

func TestChainCredentialVectors(t *testing.T) {
	cases := []struct {
		user, group string
		code        int
		want        string
	}{
		{chainTestUser, chainTestGroup, 1, "19c39bff-1534-8d61-b960-fe4ec051cbbb"},
		{chainTestUser, chainTestGroup, 2, "2cb08502-6a66-850e-8d0b-b7dea4e2c020"},
		{chainTestUser2, chainTestGroup, 1, "3683fc4c-627f-89c8-a9e4-783f39c3a10f"},
	}
	for _, c := range cases {
		if got := ChainCredential(c.user, c.group, c.code); got != c.want {
			t.Errorf("ChainCredential(%s,%s,%d)=%s want %s", c.user, c.group, c.code, got, c.want)
		}
	}
	// 大小写与首尾空白不影响结果
	if ChainCredential(strings.ToUpper(chainTestUser), " "+chainTestGroup+" ", 1) != cases[0].want {
		t.Error("大小写、空白应被规范化")
	}
}

var chainUUIDForm = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestChainCredentialShape(t *testing.T) {
	seen := map[string]bool{}
	for code := 1; code <= 50; code++ {
		c := ChainCredential(chainTestUser, chainTestGroup, code)
		if !chainUUIDForm.MatchString(c) {
			t.Fatalf("编号 %d 的凭据不是版本 8 的 UUID 形状：%s", code, c)
		}
		if seen[c] {
			t.Fatalf("编号 %d 的凭据重复：%s", code, c)
		}
		seen[c] = true
		if c == chainTestUser {
			t.Fatal("派生凭据不能等于用户 UUID")
		}
	}
}

func TestTakeCredentialOnce(t *testing.T) {
	plain := Node{Name: "p"}
	if got := plain.takeCredential(chainTestUser); got != chainTestUser {
		t.Fatalf("普通线路要原样用用户 UUID，得 %s", got)
	}
	n := Node{Name: "m", ChainGroup: chainTestGroup, ChainCode: 2}
	want := ChainCredential(chainTestUser, chainTestGroup, 2)
	first := n.takeCredential(chainTestUser)
	if first != want {
		t.Fatalf("成员线路凭据 %s want %s", first, want)
	}
	// 取走后清零：嵌套调用（Stash 调 Clash）再取时必须原样返回，不派生第二次
	if second := n.takeCredential(first); second != first {
		t.Fatalf("同一副本不能派生两次：%s -> %s", first, second)
	}
}

// 各格式的真实输出里，成员线路用派生凭据，同组另一成员与普通线路各用各的。
func TestChainMemberLinesUseDerivedCredential(t *testing.T) {
	member := func(name string, code int) Node {
		return Node{
			Name: name, Type: "vless", Host: "entry.example.com", Port: 443,
			Config: map[string]any{
				"network": "tcp", "security": "reality", "server_name": "www.example.com",
				"reality_public_key": "pub", "reality_short_id": "ab", "flow": "xtls-rprx-vision",
				"fingerprint": "chrome",
			},
			ChainGroup: chainTestGroup, ChainCode: code,
		}
	}
	plain := member("普通", 0)
	plain.ChainGroup = ""
	nodes := []Node{member("落地一", 1), member("落地二", 2), plain}
	want1 := ChainCredential(chainTestUser, chainTestGroup, 1)
	want2 := ChainCredential(chainTestUser, chainTestGroup, 2)

	for _, f := range []Format{FormatClash, FormatSingbox, FormatURI} {
		body, _, _ := RenderRequest(Request{Format: f, Nodes: nodes, ProxyUUID: chainTestUser})
		text := string(body)
		if f == FormatURI {
			// URI 列表整体是 base64
			dec, err := base64.StdEncoding.DecodeString(text)
			if err != nil {
				t.Fatalf("URI 列表不是 base64：%v", err)
			}
			text = string(dec)
		}
		if !strings.Contains(text, want1) || !strings.Contains(text, want2) {
			t.Errorf("格式 %v 里没有两个成员各自的派生凭据", f)
		}
		if strings.Count(text, chainTestUser) < 1 {
			t.Errorf("格式 %v 里普通线路应仍用用户 UUID", f)
		}
	}
	// 渲染不改调用方的节点
	for _, n := range nodes[:2] {
		if n.ChainCode == 0 {
			t.Fatal("渲染不应改动调用方传入的节点")
		}
	}
}

// mieru 入口的成员线路：Clash 里账号名与口令都是该成员的派生凭据，传输方式沿用入口节点。
func TestChainMemberMieruLinesUseDerivedCredential(t *testing.T) {
	n := func(name string, code int) Node {
		return Node{Name: name, Type: "mieru", Host: "entry.example.com", Port: 443,
			Config: map[string]any{"transport": "tcp"}, ChainGroup: chainTestGroup, ChainCode: code}
	}
	body, _, _ := RenderRequest(Request{Format: FormatClash, Nodes: []Node{n("落地一", 1), n("落地二", 2)}, ProxyUUID: chainTestUser})
	text := string(body)
	for _, code := range []int{1, 2} {
		cred := ChainCredential(chainTestUser, chainTestGroup, code)
		if !strings.Contains(text, `username: "`+cred+`"`) || !strings.Contains(text, `password: "`+cred+`"`) {
			t.Fatalf("编号 %d 的 mieru 线路应以派生凭据作账号名和口令：\n%s", code, text)
		}
	}
	if strings.Contains(text, chainTestUser) {
		t.Fatal("成员线路不该出现用户本人的 UUID")
	}
}
