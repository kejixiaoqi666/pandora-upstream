package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	nodegrpc "github.com/aegispanel/aegis/internal/module/node/grpc"
	"github.com/aegispanel/aegis/internal/pkg/config"
	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

var deepHuntNodeTables = append(append([]string(nil), deepHuntIDORTables...),
	"node_pools", "node_pool_members", "node_pool_user_groups", "plan_node_pools",
	"node_traffic_reports", "node_user_traffic_hourly",
	"bootstrap_tokens", "server_identities", "server_instances",
	"node_ca",
)

func mustECDSACSR(t *testing.T, cn string) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: cn},
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, der
}

func clientCertFromEnroll(t *testing.T, res *nodev1.EnrollResponse, key *ecdsa.PrivateKey) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	var certs [][]byte
	rest := res.GetCertChainPem()
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if blk.Type == "CERTIFICATE" {
			certs = append(certs, blk.Bytes)
		}
	}
	if len(certs) == 0 {
		t.Fatal("Enroll 没回客户端证书")
	}
	leaf, err := x509.ParseCertificate(certs[0])
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(res.GetCaBundlePem()) {
		t.Fatal("CA PEM 解析失败")
	}
	return tls.Certificate{
		Certificate: certs,
		PrivateKey:  key,
		Leaf:        leaf,
	}, pool
}

// TestNodeChannelSecurityDeepHunt 对真节点 gRPC 通道与 HTTP /pdnd/ 端点做完整对抗测试：
//  1. 匿名/未携 mTLS 客户端证书调 ControlService.Session 被拒（Unauthenticated）；
//  2. 不存在的、过期的、以及已用过的 bootstrap token 均被 Enroll 统一拒绝（PermissionDenied），且无越权重用；
//  3. Server A 携带已吊销的旧身份或用 A 的证书试图伪造 Server B 节点流量 / 跨池 UID / 负数与 0 UID /
//     >30GB 单条与跨 ChainCode 拆分超限 / 重复或篡改 report_id 均被拒绝或安全丢弃且不计费；
//  4. Roster 严格按服务器所属池隔离：Server A 只拿到 Pool A 名单，绝不泄露 Pool B 的用户；
//  5. 吊销身份后旧连接收 Tombstone + x-pandora-reenroll=required，且无法再用旧证书重连；
//  6. HTTP /pdnd/install.sh 与 /pdnd/bin/* 路径穿越全部 404，脚本不含后台密钥。
func TestNodeChannelSecurityDeepHunt(t *testing.T) {
	d := testkit.DB(t)
	mr, rdb := testkit.Redis(t)
	cfg := testConfig(t)
	cfg.Redis.URL = config.Secret("redis://" + mr.Addr() + "/0")
	cfg.GRPC.Node.PublicHost = "node.example.test"
	cfg.GRPC.Node.Addr = "127.0.0.1:0"
	r := &runtime{cfg: cfg, log: zap.NewNop(), db: d, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)

	hub := realtime.NewHub(nil, nil, 100)
	pub, adm := newEngines(r, svc, hub, metrics.NewHTTP(prometheus.NewRegistry()))
	s := &stack{t: t, cfg: cfg, db: d, mr: mr, svc: svc, pub: pub, adm: adm}
	testkit.Truncate(t, s.db, deepHuntNodeTables...)

	reg := prometheus.NewRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	nc, err := setupNodeChannel(ctx, r, svc, reg)
	if err != nil {
		t.Fatalf("setupNodeChannel: %v", err)
	}
	if nc.server == nil {
		t.Fatal("node gRPC server 未初始化")
	}
	go nc.sessions.Run(ctx)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = nc.server.ServeListener(lis)
	}()
	t.Cleanup(func() {
		sctx, sc := context.WithTimeout(context.Background(), 2*time.Second)
		defer sc()
		_ = nc.server.Shutdown(sctx)
	})

	dialBuf := func(tlsCfg *tls.Config) *grpc.ClientConn {
		conn, err := grpc.NewClient(lis.Addr().String(),
			grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)),
		)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}

	caBundle, err := svc.fleet.LoadOrCreateCA(ctx, svc.sealer)
	if err != nil {
		t.Fatal(err)
	}
	rootPool := x509.NewCertPool()
	rootPool.AddCert(caBundle.Certificate())

	// 1) 未带客户端证书访问 ControlService.Session -> Unauthenticated
	unauthConn := dialBuf(&tls.Config{MinVersion: tls.VersionTLS13, ServerName: "node.example.test", RootCAs: rootPool})
	unauthStream, err := nodev1.NewControlServiceClient(unauthConn).Session(ctx)
	if err == nil {
		_, err = unauthStream.Recv()
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("无客户端证书应回 Unauthenticated，实际 %v", err)
	}

	// 2) 建 Server A / Server B，Pool A / Pool B，Node A (on Server A) / Node B (on Server B)
	_, adminTok := s.admin()
	gw := newFakeGateway(t)
	epayCode := s.epayProvider(gw.srv.URL)
	var poolA, poolB, srvA, srvB, nodeA, nodeB uuid.UUID
	s.scan(`INSERT INTO node_pools (code, name, status) VALUES (?, '池A', 'active') RETURNING id`, []any{"pa-" + randHex(6)}, &poolA)
	s.scan(`INSERT INTO node_pools (code, name, status) VALUES (?, '池B', 'active') RETURNING id`, []any{"pb-" + randHex(6)}, &poolB)
	s.scan(`INSERT INTO servers (name, status, last_heartbeat_at) VALUES (?, 'ready', now()) RETURNING id`, []any{"srvA-" + randHex(4)}, &srvA)
	s.scan(`INSERT INTO servers (name, status, last_heartbeat_at) VALUES (?, 'ready', now()) RETURNING id`, []any{"srvB-" + randHex(4)}, &srvB)
	s.scan(`INSERT INTO nodes (name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4, protocol_schema_version, protocol_config)
		VALUES (?, '节点A', ?, 'active', 'vless', 'a.example.test', 24001, 'tcp', 1, '{"flow":"xtls-rprx-vision"}'::jsonb) RETURNING id`,
		[]any{"nA-" + randHex(6), srvA}, &nodeA)
	s.scan(`INSERT INTO nodes (name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4, protocol_schema_version, protocol_config)
		VALUES (?, '节点B', ?, 'active', 'vless', 'b.example.test', 24002, 'tcp', 1, '{"flow":"xtls-rprx-vision"}'::jsonb) RETURNING id`,
		[]any{"nB-" + randHex(6), srvB}, &nodeB)
	s.exec(`INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?), (?, ?)`, nodeA, poolA, nodeB, poolB)

	// 建 Plan A (仅 Pool A) 和 Plan B (仅 Pool B)，User X 买 Plan A，User Y 买 Plan B
	planA, priceA := s.plan(1000)
	planB, priceB := s.plan(1000)
	s.exec(`INSERT INTO plan_node_pools (plan_id, pool_id) VALUES (?, ?), (?, ?)`, planA, poolA, planB, poolB)
	uidX, tokX := s.user()
	uidY, tokY := s.user()
	_, otnX := s.buyAndPay(tokX, planA, priceA, epayCode)
	_, otnY := s.buyAndPay(tokY, planB, priceB, epayCode)
	if st, body := s.epayCallback(epayCode, "EP-NODE-X", otnX, 1000); st != http.StatusOK || body != "success" {
		t.Fatalf("UserX 付款 %d %s", st, body)
	}
	if st, body := s.epayCallback(epayCode, "EP-NODE-Y", otnY, 1000); st != http.StatusOK || body != "success" {
		t.Fatalf("UserY 付款 %d %s", st, body)
	}
	var subX, subY uuid.UUID
	var nodeUIDX, nodeUIDY int64
	s.scan(`SELECT id, node_uid FROM subscriptions WHERE user_id = ? LIMIT 1`, []any{uidX}, &subX, &nodeUIDX)
	s.scan(`SELECT id, node_uid FROM subscriptions WHERE user_id = ? LIMIT 1`, []any{uidY}, &subY, &nodeUIDY)

	// 3) 真 admin 接口签发 bootstrap token 并测试：
	//    (a) 不存在的 token 被拒；(b) 过期的 token 被拒；(c) 合法 Enroll 后 token 不能被其他 request_id 重用
	issueToken := func(serverID uuid.UUID) string {
		st, body := s.api(s.adm, adminTok, http.MethodPost, "/v1/servers/"+serverID.String()+"/bootstrap-token", `{"ttl_minutes":20}`)
		if st != http.StatusCreated {
			t.Fatalf("签发 bootstrap token %d %s", st, body)
		}
		return decode[struct {
			Token string `json:"token"`
		}](t, body).Token
	}
	tokExp := "expired-token-" + randHex(8)
	expSum := sha256.Sum256([]byte(tokExp))
	s.exec(`INSERT INTO bootstrap_tokens (server_id, token_sha256, created_at, expires_at)
		VALUES (?, ?, now() - interval '30 minutes', now() - interval '10 minutes')`,
		srvA, hex.EncodeToString(expSum[:]))

	tokSrvA := issueToken(srvA)
	tokSrvB := issueToken(srvB)

	enrClient := nodev1.NewEnrollmentServiceClient(unauthConn)
	keyBad, csrBad := mustECDSACSR(t, "bad")
	_ = keyBad
	for _, tc := range []struct {
		name string
		tok  string
	}{
		{"unknown", "not-a-real-token-" + randHex(8)},
		{"expired", tokExp},
	} {
		_, err := enrClient.Enroll(ctx, &nodev1.EnrollRequest{
			Token: tc.tok, CsrDer: csrBad, RequestId: "req-" + tc.name,
		})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("Enroll(%s) 应回 PermissionDenied，实际 %v", tc.name, err)
		}
	}

	// 合法 Enroll Server A & Server B
	keyA, csrA := mustECDSACSR(t, srvA.String())
	enrA, err := enrClient.Enroll(ctx, &nodev1.EnrollRequest{Token: tokSrvA, CsrDer: csrA, RequestId: "req-a-1"})
	if err != nil {
		t.Fatalf("Enroll A: %v", err)
	}
	// 用同一 tokSrvA + 新 request_id 重放 -> PermissionDenied
	if _, err := enrClient.Enroll(ctx, &nodev1.EnrollRequest{Token: tokSrvA, CsrDer: csrA, RequestId: "req-a-2"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("重用已消费 bootstrap token（换 request_id）应回 PermissionDenied，实际 %v", err)
	}
	// 用同一 tokSrvA + 同 request_id + 换公钥 -> PermissionDenied
	_, csrAlt := mustECDSACSR(t, srvA.String())
	if _, err := enrClient.Enroll(ctx, &nodev1.EnrollRequest{Token: tokSrvA, CsrDer: csrAlt, RequestId: "req-a-1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("同 request_id 换公钥应回 PermissionDenied，实际 %v", err)
	}

	keyB, csrB := mustECDSACSR(t, srvB.String())
	enrB, err := enrClient.Enroll(ctx, &nodev1.EnrollRequest{Token: tokSrvB, CsrDer: csrB, RequestId: "req-b-1"})
	if err != nil {
		t.Fatalf("Enroll B: %v", err)
	}

	// 4) 用 Server A / Server B 客户端证书建 ControlService.Session 流，核对 Roster 跨池隔离
	certA, poolCA := clientCertFromEnroll(t, enrA, keyA)
	certB, _ := clientCertFromEnroll(t, enrB, keyB)
	connA := dialBuf(&tls.Config{MinVersion: tls.VersionTLS13, ServerName: "node.example.test", RootCAs: poolCA, Certificates: []tls.Certificate{certA}})
	connB := dialBuf(&tls.Config{MinVersion: tls.VersionTLS13, ServerName: "node.example.test", RootCAs: poolCA, Certificates: []tls.Certificate{certB}})

	openStream := func(conn *grpc.ClientConn) (nodev1.ControlService_SessionClient, map[uuid.UUID]map[int64]bool) {
		stream, err := nodev1.NewControlServiceClient(conn).Session(ctx)
		if err != nil {
			t.Fatalf("建控制流: %v", err)
		}
		if err := stream.Send(&nodev1.SessionRequest{
			Seq: 1,
			Body: &nodev1.SessionRequest_Hello{
				Hello: &nodev1.Hello{AgentVersion: "1.0.0"},
			},
		}); err != nil {
			t.Fatalf("发 Hello: %v", err)
		}
		rosters := map[uuid.UUID]map[int64]bool{}
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			msg, err := stream.Recv()
			if err != nil {
				t.Fatalf("收 Welcome/UsersFull: %v", err)
			}
			if uf := msg.GetUsersFull(); uf != nil {
				nid := uuid.MustParse(uf.GetNodeId())
				if rosters[nid] == nil {
					rosters[nid] = map[int64]bool{}
				}
				for _, u := range uf.GetUsers() {
					rosters[nid][u.GetUid()] = true
				}
				if err := stream.Send(&nodev1.SessionRequest{
					Seq: 2,
					Body: &nodev1.SessionRequest_UsersAck{
						UsersAck: &nodev1.UsersAck{NodeId: uf.GetNodeId(), Version: uf.GetVersion(), Ok: true},
					},
				}); err != nil {
					t.Fatalf("发 UsersAck: %v", err)
				}
				break
			}
		}
		return stream, rosters
	}

	streamA, rosterA := openStream(connA)
	streamB, rosterB := openStream(connB)
	defer func() { _ = streamB.CloseSend() }()
	if !rosterA[nodeA][nodeUIDX] || rosterA[nodeA][nodeUIDY] || len(rosterA[nodeB]) > 0 {
		t.Fatalf("Server A 名单跨池/跨服务器泄漏! rosterA=%v want nodeUIDX=%d forbid nodeUIDY=%d", rosterA, nodeUIDX, nodeUIDY)
	}
	if !rosterB[nodeB][nodeUIDY] || rosterB[nodeB][nodeUIDX] || len(rosterB[nodeA]) > 0 {
		t.Fatalf("Server B 名单跨池/跨服务器泄漏! rosterB=%v want nodeUIDY=%d forbid nodeUIDX=%d", rosterB, nodeUIDY, nodeUIDX)
	}

	// 5) Server A 伪造/异常流量上报与重放
	sendTrafficAndWaitAck := func(reportID string, seq uint64, entries []*nodev1.TrafficEntry) {
		if err := streamA.Send(&nodev1.SessionRequest{
			Seq: seq,
			Body: &nodev1.SessionRequest_Traffic{
				Traffic: &nodev1.TrafficReport{ReportId: reportID, Entries: entries},
			},
		}); err != nil {
			t.Fatalf("发 Traffic %s: %v", reportID, err)
		}
		for {
			msg, err := streamA.Recv()
			if err != nil {
				t.Fatalf("等 TrafficAck %s: %v", reportID, err)
			}
			if ack := msg.GetTrafficAck(); ack != nil && ack.GetReportId() == reportID {
				return
			}
		}
	}

	// 5a) 跨服务器伪造 Node B + 负数/0 UID + 跨池 UID + >30GB 单条 + 跨 ChainCode 拆分超限 (20GB+20GB)
	sendTrafficAndWaitAck("rep-forged-1", 3, []*nodev1.TrafficEntry{
		{NodeId: nodeB.String(), Uid: nodeUIDY, Upload: 5000, Download: 5000},
		{NodeId: nodeA.String(), Uid: 0, Upload: 1000, Download: 1000},
		{NodeId: nodeA.String(), Uid: -99, Upload: 1000, Download: 1000},
		{NodeId: nodeA.String(), Uid: nodeUIDY, Upload: 5000, Download: 5000},
		{NodeId: nodeA.String(), Uid: nodeUIDX, Upload: 31_000_000_000, Download: 0},
		{NodeId: nodeA.String(), Uid: nodeUIDX, ChainCode: 1, Upload: 20_000_000_000, Download: 0},
		{NodeId: nodeA.String(), Uid: nodeUIDX, ChainCode: 2, Upload: 20_000_000_000, Download: 0},
	})
	var consX, consY int64
	s.scan(`SELECT consumed FROM quota_balances WHERE subscription_id = ?`, []any{subX}, &consX)
	s.scan(`SELECT consumed FROM quota_balances WHERE subscription_id = ?`, []any{subY}, &consY)
	if consX != 0 || consY != 0 {
		t.Fatalf("伪造/跨服/跨池/超限流量不应产生扣费! consX=%d consY=%d", consX, consY)
	}

	// 5b) 正常上报 1000+2000=3000 字节 + 相同 report_id 重放 + 同 report_id 篡改载荷
	sendTrafficAndWaitAck("rep-ok-1", 4, []*nodev1.TrafficEntry{
		{NodeId: nodeA.String(), Uid: nodeUIDX, Upload: 1000, Download: 2000},
	})
	sendTrafficAndWaitAck("rep-ok-1", 5, []*nodev1.TrafficEntry{
		{NodeId: nodeA.String(), Uid: nodeUIDX, Upload: 1000, Download: 2000},
	})
	sendTrafficAndWaitAck("rep-ok-1", 6, []*nodev1.TrafficEntry{
		{NodeId: nodeA.String(), Uid: nodeUIDX, Upload: 999999, Download: 999999},
	})
	s.scan(`SELECT consumed FROM quota_balances WHERE subscription_id = ?`, []any{subX}, &consX)
	if consX != 3000 {
		t.Fatalf("相同 report_id 重放与篡改后应严格只计费 3000，实际 %d", consX)
	}

	// 6) 吊销 Server A 身份：当前流必须被踢掉且重连被 PermissionDenied + x-pandora-reenroll=required 拒绝
	if st, body := s.api(s.adm, adminTok, http.MethodPost, "/v1/nodes/"+nodeA.String()+"/revoke-identity", `{"reason":"安全演练"}`); st != http.StatusOK && st != http.StatusNoContent {
		t.Fatalf("吊销服务器身份 %d %s", st, body)
	}
	var errClose error
	for range 10 {
		_, errClose = streamA.Recv()
		if errClose != nil {
			break
		}
	}
	if status.Code(errClose) != codes.PermissionDenied {
		t.Fatalf("吊销身份后在途流应以 PermissionDenied 结束，实际 %v", errClose)
	}
	if reStream, errRe := nodev1.NewControlServiceClient(connA).Session(ctx); errRe == nil {
		_, errRe = reStream.Recv()
		if status.Code(errRe) != codes.PermissionDenied {
			t.Fatalf("吊销后拿旧证书重连应被 PermissionDenied 拒绝，实际 %v", errRe)
		}
		if vals := reStream.Trailer().Get(nodegrpc.TrailerReenroll); len(vals) == 0 || vals[0] != "required" {
			t.Fatalf("吊销重连应附带 %s=required trailer，实际 %v", nodegrpc.TrailerReenroll, reStream.Trailer())
		}
	}

	// 7) HTTP /pdnd/* 安全核查（路径穿越与安装脚本零密钥）
	for _, badPath := range []string{"/pdnd/bin/../../etc/passwd", "/pdnd/bin/id_ed25519", "/pdnd/sha256/shadow"} {
		st, _ := s.do(s.pub, http.MethodGet, badPath, "", nil)
		if st != http.StatusNotFound {
			t.Fatalf("HTTP %s 应 404，实际 %d", badPath, st)
		}
	}
	stSh, shBody := s.do(s.pub, http.MethodGet, "/pdnd/install.sh", "", nil)
	if stSh != http.StatusOK && stSh != http.StatusServiceUnavailable {
		t.Fatalf("/pdnd/install.sh 非预期状态 %d", stSh)
	}
	for _, secret := range []string{"PANDORA_AUTH", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", strings.Repeat("a", 32), strings.Repeat("b", 32)} {
		if strings.Contains(shBody, secret) {
			t.Fatalf("/pdnd/install.sh 竟泄漏秘密片段 %q", secret)
		}
	}
}
