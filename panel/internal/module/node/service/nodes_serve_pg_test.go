package service

// 新建即上线（CreateNodeServing）的 PG 测试：条件满足直接在役，条件不满足留草稿并说明原因，不撤销已建的节点。

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCreateNodeServingPG(t *testing.T) {
	e, ctx := newInvEnv(t)

	// 已接入的服务器：保存即在役，服务器一并转 ready
	srv := e.server(t, ctx, "serve-ok")
	e.enroll(t, ctx, srv.ID)
	srvID := srv.ID
	on, err := e.svc.CreateNodeServing(ctx, true, NodeInput{
		Name: e.name("serve-on"), ServerID: &srvID, NodeType: "shadowsocks",
		ServerHost: "203.0.113.20", ServerPort: 23101, ProtocolConfig: json.RawMessage(invSSConfig),
	})
	if err != nil {
		t.Fatal(err)
	}
	if on.ServingStatus != NodeActive {
		t.Fatalf("已接入的服务器上应直接在役：%s %v", on.ServingStatus, on.Warnings)
	}
	if got, err := e.svc.GetServer(ctx, srv.ID); err != nil || got.Status != ServerReady {
		t.Fatalf("服务器应转 ready：%v %v", got.Status, err)
	}

	// 没接入的服务器：节点建好留草稿，提示开头说明已保存为隐藏
	raw := e.server(t, ctx, "serve-raw")
	rawID := raw.ID
	hidden, err := e.svc.CreateNodeServing(ctx, true, NodeInput{
		Name: e.name("serve-hidden"), ServerID: &rawID, NodeType: "shadowsocks",
		ServerHost: "203.0.113.21", ServerPort: 23102, ProtocolConfig: json.RawMessage(invSSConfig),
	})
	if err != nil {
		t.Fatal(err)
	}
	if hidden.ServingStatus != NodeDraft || !hasPrefixed(hidden.Warnings, nodeSavedHiddenPrefix+serverNotEnrolledMsg) {
		t.Fatalf("没接入应留草稿并提示：%s %v", hidden.ServingStatus, hidden.Warnings)
	}

	// 不绑服务器：留草稿，提示要先绑
	ub, err := e.svc.CreateNodeServing(ctx, true, NodeInput{
		Name: e.name("serve-ub"), NodeType: "shadowsocks", ProtocolConfig: json.RawMessage(invSSConfig),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ub.ServingStatus != NodeDraft || !hasPrefixed(ub.Warnings, nodeSavedHiddenPrefix+nodeUnboundActivateMsg) {
		t.Fatalf("未绑应留草稿并提示：%s %v", ub.ServingStatus, ub.Warnings)
	}

	// activate=false：照旧只建草稿，没有提示
	off, err := e.svc.CreateNodeServing(ctx, false, NodeInput{
		Name: e.name("serve-off"), ServerID: &srvID, NodeType: "shadowsocks",
		ServerHost: "203.0.113.20", ServerPort: 23103, ProtocolConfig: json.RawMessage(invSSConfig),
	})
	if err != nil {
		t.Fatal(err)
	}
	if off.ServingStatus != NodeDraft || hasPrefixed(off.Warnings, nodeSavedHiddenPrefix) {
		t.Fatalf("不勾上线应是草稿且无隐藏提示：%s %v", off.ServingStatus, off.Warnings)
	}
}

// hasPrefixed 判断提示里有没有以 want 开头的一条。
func hasPrefixed(warnings []string, want string) bool {
	for _, w := range warnings {
		if strings.HasPrefix(w, want) {
			return true
		}
	}
	return false
}
