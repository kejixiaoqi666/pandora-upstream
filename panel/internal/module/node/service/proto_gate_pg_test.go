package service

// 三协议能力门的保存路径（真库）：新建、绑定、换协议（含 PATCH 改 node_type）都要服务器全部在线实例报了 proto_*_v1。

import (
	"encoding/json"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestProtoGateSavePaths(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "proto-old")

	createHY3 := func(name string, port int) error {
		_, err := e.svc.CreateNode(ctx, NodeInput{Name: e.name(name), ServerID: &srv.ID, NodeType: "hy3",
			ServerHost: "203.0.113.10", ServerPort: port, ProtocolConfig: json.RawMessage(invHy2Config)})
		return err
	}
	// 不在线、旧节点端：新建 hy3 拒绝，标在 node_type
	if ee := invWantCode(t, createHY3("offline", 31443), errs.ValidationFailed); ee.Fields["node_type"] == "" {
		t.Fatalf("不在线应标在 node_type：%v", ee.Fields)
	}
	hopSessions(t, e, srv.ID, FeatureUsersDelta, FeatureHy2Hop)
	_ = invWantCode(t, createHY3("old-agent", 31443), errs.ValidationFailed)

	// PATCH 不能绕过：已有的 hysteria2 改成 hy3 同样拒绝（同端口同 L4，不经端口认领那一段）
	n := e.hy2Node(t, ctx, srv.ID, "plain", 31444)
	hy3 := "hy3"
	_, err := e.svc.PatchNode(ctx, n.ID, NodePatch{RowVersion: n.RowVersion, NodeType: &hy3, ProtocolConfig: json.RawMessage(invHy2Config)})
	if ee := invWantCode(t, err, errs.ValidationFailed); ee.Fields["node_type"] == "" {
		t.Fatalf("换协议应标在 node_type：%v", ee.Fields)
	}

	// 没绑服务器的草稿能建；绑到不支持的服务器拒绝
	draft, err := e.svc.CreateNode(ctx, NodeInput{Name: e.name("unbound"), NodeType: "hy3",
		ServerHost: "203.0.113.10", ProtocolConfig: json.RawMessage(invHy2Config)})
	if err != nil {
		t.Fatalf("没绑服务器的 hy3 草稿应能建：%v", err)
	}
	port := 31445
	_, err = e.svc.BindNode(ctx, draft.ID, NodeBindInput{RowVersion: draft.RowVersion, ServerID: srv.ID, ServerPort: &port})
	_ = invWantCode(t, err, errs.ValidationFailed)

	// 节点端升级后（全部在线实例报了能力）：新建、换协议都放行
	hopSessions(t, e, srv.ID, FeatureUsersDelta, FeatureHy2Hop, FeatureProtoHY3)
	if err := createHY3("new-agent", 31446); err != nil {
		t.Fatalf("支持 hy3 的服务器应能建：%v", err)
	}
	n2 := e.hy2Node(t, ctx, srv.ID, "plain2", 31447)
	if _, err := e.svc.PatchNode(ctx, n2.ID, NodePatch{RowVersion: n2.RowVersion, NodeType: &hy3, ProtocolConfig: json.RawMessage(invHy2Config)}); err != nil {
		t.Fatalf("支持 hy3 的服务器应能换协议：%v", err)
	}
}

// fraw 改成媒体模式要 fraw_media_v1：同协议改 mode 也过门（needsNewFeatures），只报 proto_fraw_v1 的服务器拒绝。
func TestFrawMediaGateSavePaths(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "fraw-media")
	hopSessions(t, e, srv.ID, FeatureUsersDelta, FeatureProtoFraw)
	channel := json.RawMessage(`{"network":"tcp","mode":"datachannel","cert_mode":"self","candidate_ips":"203.0.113.10"}`)
	media := json.RawMessage(`{"network":"tcp","mode":"media","cert_mode":"self","candidate_ips":"203.0.113.10"}`)
	n, err := e.svc.CreateNode(ctx, NodeInput{Name: e.name("fraw-dc"), ServerID: &srv.ID, NodeType: "fraw",
		ServerHost: "203.0.113.10", ServerPort: 31460, ProtocolConfig: channel})
	if err != nil {
		t.Fatalf("只报 proto_fraw_v1 也能建 DataChannel 节点：%v", err)
	}
	_, err = e.svc.CreateNode(ctx, NodeInput{Name: e.name("fraw-media"), ServerID: &srv.ID, NodeType: "fraw",
		ServerHost: "203.0.113.10", ServerPort: 31461, ProtocolConfig: media})
	if ee := invWantCode(t, err, errs.ValidationFailed); ee.Fields["node_type"] == "" {
		t.Fatalf("新建媒体节点应标在 node_type：%v", ee.Fields)
	}
	_, err = e.svc.PatchNode(ctx, n.ID, NodePatch{RowVersion: n.RowVersion, ProtocolConfig: media})
	if ee := invWantCode(t, err, errs.ValidationFailed); ee.Fields["node_type"] == "" {
		t.Fatalf("PATCH 改成媒体模式应标在 node_type：%v", ee.Fields)
	}
	hopSessions(t, e, srv.ID, FeatureUsersDelta, FeatureProtoFraw, FeatureFrawMedia)
	if _, err := e.svc.PatchNode(ctx, n.ID, NodePatch{RowVersion: n.RowVersion, ProtocolConfig: media}); err != nil {
		t.Fatalf("报了 fraw_media_v1 应能改成媒体模式：%v", err)
	}
}
