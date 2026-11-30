package node

import (
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 向量与面板 subscription/render/chain_test.go 的 TestChainCredentialVectors 相同；改算法要两边一起改。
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
		if got := chainCredential(c.user, c.group, c.code); got != c.want {
			t.Errorf("chainCredential(%s,%s,%d)=%s want %s", c.user, c.group, c.code, got, c.want)
		}
	}
}

func TestParseChain(t *testing.T) {
	if st, err := parseChain(map[string]any{}); err != nil || len(st.codes) != 0 {
		t.Fatalf("没有 chain 键应是零值：%+v %v", st, err)
	}
	st, err := parseChain(map[string]any{"chain": map[string]any{
		"group_id": chainTestGroup,
		"members":  []any{map[string]any{"code": float64(3)}, map[string]any{"code": float64(1)}, map[string]any{"code": float64(3)}},
	}})
	if err != nil || st.group != chainTestGroup || len(st.codes) != 2 || st.codes[0] != 1 || st.codes[1] != 3 {
		t.Fatalf("应去重升序：%+v %v", st, err)
	}
	for _, bad := range []any{
		"x",
		map[string]any{"members": []any{}},
		map[string]any{"group_id": "g", "members": "x"},
		map[string]any{"group_id": "g", "members": []any{map[string]any{"code": float64(0)}}},
	} {
		if _, err := parseChain(map[string]any{"chain": bad}); err == nil {
			t.Fatalf("应拒绝 %v", bad)
		}
	}
}

func TestChainExpandAndDiff(t *testing.T) {
	users := []core.User{{ID: 7, UUID: chainTestUser, SpeedLimit: 100, DeviceLimit: 3}}
	st := chainState{group: chainTestGroup, codes: []int{1, 2}}
	got := st.expand(users)
	if len(got) != 3 || got[0] != users[0] {
		t.Fatalf("本人在前加两个别名：%+v", got)
	}
	for i, code := range []int{1, 2} {
		a := got[i+1]
		if a.ID != 7 || a.ChainCode != code || a.UUID != chainCredential(chainTestUser, chainTestGroup, code) || a.SpeedLimit != 100 || a.DeviceLimit != 3 {
			t.Fatalf("别名不对：%+v", a)
		}
	}
	creds := st.expandCredentials([]string{chainTestUser})
	if len(creds) != 3 || creds[1] != got[1].UUID {
		t.Fatalf("删凭据要带上别名：%v", creds)
	}
	if out := (chainState{}).expand(users); len(out) != 1 {
		t.Fatal("没有链式时原样返回")
	}

	// 编号差集：1,2 → 2,3 删 1 加 3；换组整套换
	add, del := diffAliases(st, chainState{group: chainTestGroup, codes: []int{2, 3}}, users)
	if len(add) != 1 || add[0].ChainCode != 3 || len(del) != 1 || del[0] != chainCredential(chainTestUser, chainTestGroup, 1) {
		t.Fatalf("差集不对：%+v %v", add, del)
	}
	add, del = diffAliases(st, chainState{group: "other", codes: []int{1}}, users)
	if len(add) != 1 || len(del) != 2 {
		t.Fatalf("换组应整套换：%+v %v", add, del)
	}
}

func chainDoc(codes ...int) map[string]any {
	members := make([]any, 0, len(codes))
	for _, c := range codes {
		members = append(members, map[string]any{"code": float64(c)})
	}
	return map[string]any{
		"server_port": 18090,
		"chain":       map[string]any{"group_id": chainTestGroup, "members": members},
		"outbounds":   []any{map[string]any{"tag": "direct", "type": "direct"}},
		"routes":      []any{map[string]any{"matcher": map[string]any{"chain_code": float64(1)}, "outbound": "direct"}},
	}
}

func inboundUsers(k *fakeKernel, tag string) map[string]core.User {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[string]core.User{}
	if in := k.inbounds[tag]; in != nil {
		for id, u := range in.users {
			out[id] = u
		}
	}
	return out
}

// 链式成员的别名账号：名单、增量、成员增减（热换，不重建入站）、整代重建都带着别名。
func TestChainAliasesFollowRosterAndConfig(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	ts.welcome()
	ts.config(nodeConfig(t, "n1", "vless", chainDoc(1)))
	ts.usersFull("n1", "v1", "u1", "u2")
	tag := ts.node(t, "n1").tag
	if got := inboundUsers(k, tag); len(got) != 4 {
		t.Fatalf("两个用户加各一个别名应是 4 个凭据：%d", len(got))
	}
	for _, u := range inboundUsers(k, tag) {
		if u.ChainCode != 0 && u.UUID != chainCredential(baseOf(inboundUsers(k, tag), u.ID), chainTestGroup, u.ChainCode) {
			t.Fatalf("别名凭据不对：%+v", u)
		}
	}

	// 加一个成员：热换，入站不重建，每人多一个别名
	built := k.addInboundCalls
	ts.config(nodeConfig(t, "n1", "vless", chainDoc(1, 2)))
	if k.addInboundCalls != built || !ts.node(t, "n1").hotRouting {
		t.Fatalf("成员增减不该重建入站：%d → %d", built, k.addInboundCalls)
	}
	if got := inboundUsers(k, tag); len(got) != 6 {
		t.Fatalf("加成员后应是 6 个凭据：%d", len(got))
	}

	// 去掉一个成员：它的别名撤掉
	ts.config(nodeConfig(t, "n1", "vless", chainDoc(2)))
	got := inboundUsers(k, tag)
	if len(got) != 4 {
		t.Fatalf("去掉成员后应是 4 个凭据：%d", len(got))
	}
	for _, u := range got {
		if u.ChainCode == 1 {
			t.Fatalf("编号 1 的别名应已撤掉：%+v", u)
		}
	}

	// 整代重建（端口变了）：别名随新入站一起装
	d := chainDoc(2)
	d["server_port"] = 18091
	ts.config(nodeConfig(t, "n1", "vless", d))
	if got := inboundUsers(k, tag); len(got) != 4 {
		t.Fatalf("重建后别名应还在：%d", len(got))
	}

	// 删用户：本人和别名一起撤
	ts.usersDelta("n1", "v1", "v2", nil, firstUID(inboundUsers(k, tag)))
	if got := inboundUsers(k, tag); len(got) != 2 {
		t.Fatalf("删一个用户应剩 2 个凭据：%d", len(got))
	}

	// 链式整个去掉：别名全撤
	ts.config(nodeConfig(t, "n1", "vless", map[string]any{"server_port": 18091}))
	for _, u := range inboundUsers(k, tag) {
		if u.ChainCode != 0 {
			t.Fatalf("没有链式后不该留别名：%+v", u)
		}
	}
}

func baseOf(users map[string]core.User, id int64) string {
	for uuid, u := range users {
		if u.ID == id && u.ChainCode == 0 {
			return uuid
		}
	}
	return ""
}

func firstUID(users map[string]core.User) int64 {
	var min int64 = -1
	for _, u := range users {
		if min < 0 || u.ID < min {
			min = u.ID
		}
	}
	return min
}
