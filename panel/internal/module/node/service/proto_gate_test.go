package service

import (
	"testing"

	"github.com/google/uuid"
)

// 能力门：不需要能力的协议恒放行；三协议要服务器全部在线实例都报了对应能力。
func TestProtoSupported(t *testing.T) {
	ctx := t.Context()
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	svc := &Service{sessions: m}
	serverID := uuid.New()
	if !svc.protoSupported(serverID, "vless", nil) {
		t.Fatal("不需要能力的协议不该被拦")
	}
	if svc.protoSupported(serverID, "fless", nil) {
		t.Fatal("不在线不能算支持")
	}
	if _, err := m.OpenInstanceVerified(ctx, serverID, serverID, Hello{Features: []string{FeatureProtoFless}}, nil); err != nil {
		t.Fatal(err)
	}
	if !svc.protoSupported(serverID, " FLESS ", nil) || svc.protoSupported(serverID, "fraw", nil) {
		t.Fatal("只报了 fless 的节点端：fless 支持、fraw 不支持")
	}
	if _, err := m.OpenInstanceVerified(ctx, serverID, uuid.New(), Hello{}, nil); err != nil {
		t.Fatal(err)
	}
	if svc.protoSupported(serverID, "fless", nil) {
		t.Fatal("有一个实例是旧节点端就不能算支持")
	}
}

// fraw 媒体模式另要 fraw_media_v1；只报 proto_fraw_v1 的节点端只能跑 DataChannel。
func TestFrawMediaGate(t *testing.T) {
	ctx := t.Context()
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	svc := &Service{sessions: m}
	serverID := uuid.New()
	media := []byte(`{"mode":"media"}`)
	channel := []byte(`{"mode":"datachannel"}`)
	if _, err := m.OpenInstanceVerified(ctx, serverID, serverID, Hello{Features: []string{FeatureProtoFraw}}, nil); err != nil {
		t.Fatal(err)
	}
	if !svc.protoSupported(serverID, "fraw", channel) || svc.protoSupported(serverID, "fraw", media) {
		t.Fatal("只报 proto_fraw_v1：DataChannel 能跑、媒体不能")
	}
	if _, err := m.OpenInstanceVerified(ctx, serverID, serverID, Hello{Features: []string{FeatureProtoFraw, FeatureFrawMedia}}, nil); err != nil {
		t.Fatal(err)
	}
	if !svc.protoSupported(serverID, "fraw", media) {
		t.Fatal("报了 fraw_media_v1 仍不放行媒体模式")
	}
	if !needsNewFeatures("fraw", channel, "fraw", media) || needsNewFeatures("fraw", media, "fraw", channel) || needsNewFeatures("fraw", channel, "fraw", channel) {
		t.Fatal("改成媒体模式才算多要能力")
	}
	if !needsNewFeatures("vless", nil, "fraw", channel) || needsNewFeatures("fraw", media, "vless", nil) {
		t.Fatal("换成三协议才算多要能力")
	}
}

// 能力集合翻转要能被识别（session.go 据此重算下发）：任一门禁能力在全部实例上的有无变了，签名就变。
func TestSessionsGatedFeatures(t *testing.T) {
	a := &Session{features: []string{FeatureHy2Hop, FeatureProtoHY3, FeatureUsersDelta}}
	b := &Session{features: []string{FeatureHy2Hop}}
	if got := sessionsGatedFeatures(nil); got != "" {
		t.Fatalf("没有实例应为空：%q", got)
	}
	one := map[uuid.UUID]*Session{uuid.New(): a}
	if got := sessionsGatedFeatures(one); got != FeatureHy2Hop+","+FeatureProtoHY3 {
		t.Fatalf("单实例：%q", got)
	}
	one[uuid.New()] = b
	if got := sessionsGatedFeatures(one); got != FeatureHy2Hop {
		t.Fatalf("加入旧实例后只剩共同能力：%q", got)
	}
	// Shadowsocks UoT 的订阅门也要参与：旧机器上线、下线要推进下发纪元，订阅缓存随之清掉
	uot := map[uuid.UUID]*Session{uuid.New(): {features: []string{FeatureSSUoT}}}
	if got := sessionsGatedFeatures(uot); got != FeatureSSUoT {
		t.Fatalf("Shadowsocks UoT 应参与门禁签名：%q", got)
	}
	// 节点总带宽也是降级门：旧机器上线、下线要重算下发（去键或加回）
	bw := map[uuid.UUID]*Session{uuid.New(): {features: []string{FeatureBandwidthLimit}}}
	if got := sessionsGatedFeatures(bw); got != FeatureBandwidthLimit {
		t.Fatalf("节点总带宽应参与门禁签名：%q", got)
	}
	// 出站组、出站源 IP、监听 IP 也是下发门：旧机器上线、下线要重算下发（跳过或恢复这些节点）
	x36 := map[uuid.UUID]*Session{uuid.New(): {features: []string{FeatureOutboundGroup, FeatureSendThrough, FeatureListenIP}}}
	if got := sessionsGatedFeatures(x36); got != FeatureListenIP+","+FeatureOutboundGroup+","+FeatureSendThrough {
		t.Fatalf("出站组、源 IP、监听 IP 应参与门禁签名：%q", got)
	}
}
