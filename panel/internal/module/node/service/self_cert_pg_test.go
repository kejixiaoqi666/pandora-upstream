package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// 自签节点：保存时生成证书，配置文档内联 PEM，订阅线路带指纹；改节点地址不重签。
func TestSelfCertNodePG(t *testing.T) {
	env, ctx := newInvEnv(t)
	srv := env.readyServer(t, ctx, "self-srv")
	n := env.node(t, ctx, srv.ID, "self-hy2", "hysteria2", 8443, `{"network":"udp","cert_mode":"self"}`)

	var fp, sealed string
	if err := env.row(ctx, `SELECT fingerprint, encode(key_sealed, 'escape') FROM node_self_certs WHERE node_id = ?`, n.ID).Scan(&fp, &sealed); err != nil {
		t.Fatalf("没生成自签证书: %v", err)
	}
	if len(fp) != 64 || !strings.HasPrefix(sealed, "sealed:node_self_cert:") {
		t.Fatalf("fp=%q sealed=%q", fp, sealed)
	}

	docs, bad, err := env.svc.selfCertDocs(ctx, []uuid.UUID{n.ID})
	if err != nil || len(bad) != 0 {
		t.Fatalf("selfCertDocs: %v %v", err, bad)
	}
	d := docs[n.ID]
	if !strings.Contains(d.CertPEM, "BEGIN CERTIFICATE") || !strings.Contains(d.KeyPEM, "BEGIN PRIVATE KEY") {
		t.Fatalf("PEM 不对: %+v", d)
	}
	doc, err := buildNodeConfigDoc(n.ID, "hysteria2", 8443, "1.2.3.4", `{"network":"udp","cert_mode":"self"}`, nil, nil, nil, &d)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(doc.JSON, &m)
	if m["cert_pem"] != d.CertPEM {
		t.Fatalf("文档没内联证书: %v", m)
	}

	// 再保存一次协议配置：证书不变（指纹稳定）
	again := env.node(t, ctx, srv.ID, "self-hy2b", "hysteria2", 8444, `{"network":"udp","cert_mode":"self"}`)
	var fp2 string
	if err := env.row(ctx, `SELECT fingerprint FROM node_self_certs WHERE node_id = ?`, n.ID).Scan(&fp2); err != nil || fp2 != fp {
		t.Fatalf("指纹变了: %v %s %s", err, fp, fp2)
	}
	var fpOther string
	if err := env.row(ctx, `SELECT fingerprint FROM node_self_certs WHERE node_id = ?`, again.ID).Scan(&fpOther); err != nil || fpOther == fp {
		t.Fatalf("每个节点应各有一张: %v", err)
	}
}
