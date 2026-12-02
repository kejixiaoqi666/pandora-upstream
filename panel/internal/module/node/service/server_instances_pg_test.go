package service

// 一台服务器多台机器（实例）同时接入：join 令牌加机器、重新接入只取代主实例、续期归同一台、单台吊销。环境与夹具在 identity_pg_test.go。

import (
	"context"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/reqid"
)

// identJoin 用「加机器」令牌接入一台新机器，返回它的证书序列号。
func identJoin(t *testing.T, ctx context.Context, e *identEnv, serverID uuid.UUID) *big.Int {
	t.Helper()
	out, err := e.svc.IssueBootstrapToken(e.admin, serverID, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.Enroll(ctx, EnrollInput{Token: out.Token, CSRDER: identCSR(t, identKey(t)), RequestID: reqid.New(), RemoteIP: "203.0.113.9"})
	if err != nil {
		t.Fatal(err)
	}
	return identLeaf(t, res.ChainPEM).SerialNumber
}

func authInstance(t *testing.T, ctx context.Context, e *identEnv, sid uuid.UUID, serial *big.Int) uuid.UUID {
	t.Helper()
	id, err := e.svc.AuthorizeInstance(ctx, sid, serial)
	if err != nil {
		t.Fatalf("建流校验应通过：%v", err)
	}
	return id
}

// 加机器：第二台接入后第一台的身份与会话资格照旧，两台各有自己的实例号。
func TestJoinInstanceKeepsExistingPG(t *testing.T) {
	e, ctx := newIdentEnv(t, false)
	sid := seedIdentServer(t, ctx, e, "ready")
	a := identEnroll(t, ctx, e, sid)
	b := identJoin(t, ctx, e, sid)

	if identStatus(t, ctx, e, a) != "active" || identStatus(t, ctx, e, b) != "active" {
		t.Fatal("加机器后两台都应 active")
	}
	ia, ib := authInstance(t, ctx, e, sid, a), authInstance(t, ctx, e, sid, b)
	if ia != sid {
		t.Fatalf("重新接入出的第一台是主实例（id 等于服务器 id），得到 %s", ia)
	}
	if ib == ia || ib == uuid.Nil {
		t.Fatalf("加进来的机器应有自己的实例号，得到 %s", ib)
	}
	list, err := e.svc.ServerInstances(ctx, sid)
	if err != nil || len(list) != 2 {
		t.Fatalf("应列出 2 台机器：%d %v", len(list), err)
	}
	if !list[0].Main || list[1].Main || list[1].RemoteIP != "203.0.113.9" {
		t.Fatalf("主实例在前、加进来的带接入地址：%+v", list)
	}
}

// 重新接入只取代主实例的旧身份，加进来的机器不受影响。
func TestReenrollOnlySupersedesMainInstancePG(t *testing.T) {
	e, ctx := newIdentEnv(t, false)
	sid := seedIdentServer(t, ctx, e, "ready")
	a := identEnroll(t, ctx, e, sid)
	b := identJoin(t, ctx, e, sid)
	c := identEnroll(t, ctx, e, sid)

	wantSessionRevoked(t, e.svc.AuthorizeSession(ctx, sid, a), "被重新接入取代的主实例旧证书")
	if identStatus(t, ctx, e, b) != "active" {
		t.Fatal("加进来的机器不应被重新接入取代")
	}
	if authInstance(t, ctx, e, sid, c) != sid {
		t.Fatal("重新接入的新证书仍归主实例")
	}
	authInstance(t, ctx, e, sid, b)
}

// 续期出的新证书归同一台机器：另一台的有效身份不动。
func TestRenewStaysWithinInstancePG(t *testing.T) {
	e, ctx := newIdentEnv(t, false)
	sid := seedIdentServer(t, ctx, e, "ready")
	a := identEnroll(t, ctx, e, sid)
	b := identJoin(t, ctx, e, sid)
	ib := authInstance(t, ctx, e, sid, b)
	e.advance(renewWindow)

	b2 := identRenew(t, ctx, e, sid, b)
	if got := authInstance(t, ctx, e, sid, b2); got != ib {
		t.Fatalf("续期的新证书应仍归同一台机器，得到 %s 期望 %s", got, ib)
	}
	if identStatus(t, ctx, e, b) != "superseded" {
		t.Fatal("续期转正后这台机器的旧证书应被取代")
	}
	if identStatus(t, ctx, e, a) != "active" {
		t.Fatal("另一台机器的证书不该被这台的续期影响")
	}
}

// 拿 A 服务器的证书去连 B 服务器：建流校验按（服务器, 序列号）找，对不上就拒。
func TestCertOfOtherServerRejectedPG(t *testing.T) {
	e, ctx := newIdentEnv(t, false)
	a := seedIdentServer(t, ctx, e, "ready")
	b := seedIdentServer(t, ctx, e, "ready")
	serialA := identEnroll(t, ctx, e, a)
	identEnroll(t, ctx, e, b)
	if _, err := e.svc.AuthorizeInstance(ctx, b, serialA); err == nil {
		t.Fatal("A 服务器的证书不应通过 B 服务器的建流校验")
	}
}

// 单台吊销：只作废这一台的身份并只断它的流，服务器与另一台照旧。
func TestRevokeInstanceOnlyThatOnePG(t *testing.T) {
	// 要看提交后的 Tombstone，用真提交环境
	e, ctx := newIdentEnv(t, true)
	sid := seedIdentServer(t, ctx, e, "ready")
	a := identEnroll(t, ctx, e, sid)
	b := identJoin(t, ctx, e, sid)
	ib := authInstance(t, ctx, e, sid, b)

	if err := e.svc.RevokeInstance(ctx, sid, ib); err != nil {
		t.Fatal(err)
	}
	if identStatus(t, ctx, e, b) != "revoked" || identStatus(t, ctx, e, a) != "active" {
		t.Fatal("只该吊销被点名的那台")
	}
	wantSessionRevoked(t, e.svc.AuthorizeSession(ctx, sid, b), "被吊销机器的证书")
	authInstance(t, ctx, e, sid, a)
	if got := e.tombs.instanceList(); len(got) != 1 || got[0] != ib.String()+":"+TombstoneIdentityRevoked {
		t.Fatalf("只应给被吊销的那台发 Tombstone：%v", got)
	}
	if err := e.svc.RevokeInstance(ctx, sid, ib); err == nil {
		t.Fatal("已吊销的机器再吊销应报冲突")
	}
	if err := e.svc.RevokeInstance(ctx, sid, uuid.New()); err == nil {
		t.Fatal("不属于这台服务器的实例应报不存在")
	}
}

// 加进来的机器的 Hello 只记自己的实例行，不盖服务器行上的版本与摘要（升级判定读服务器行）；主实例的照旧写服务器行。
func TestHelloOfJoinedInstanceKeepsServerAgentPG(t *testing.T) {
	e, ctx := newIdentEnv(t, false)
	sid := seedIdentServer(t, ctx, e, "ready")
	a := identEnroll(t, ctx, e, sid)
	b := identJoin(t, ctx, e, sid)
	ia, ib := authInstance(t, ctx, e, sid, a), authInstance(t, ctx, e, sid, b)
	sha := strings.Repeat("b", 64)
	at := time.Now()

	if err := e.svc.RecordHello(withInstance(ctx, ib), sid, Hello{AgentVersion: "joined-1", BinarySHA256: sha}, at); err != nil {
		t.Fatal(err)
	}
	var serverVer, serverSHA, instVer *string
	read := func() {
		t.Helper()
		if err := e.row(ctx, `SELECT agent_version, binary_sha256 FROM servers WHERE id = ?`, sid).Scan(&serverVer, &serverSHA); err != nil {
			t.Fatal(err)
		}
		if err := e.row(ctx, `SELECT agent_version FROM server_instances WHERE id = ?`, ib).Scan(&instVer); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if instVer == nil || *instVer != "joined-1" {
		t.Fatalf("加进来的机器的版本应记在实例行：%v", instVer)
	}
	if serverSHA != nil && *serverSHA == sha {
		t.Fatalf("加进来的机器不该改服务器行的摘要")
	}

	if err := e.svc.RecordHello(withInstance(ctx, ia), sid, Hello{AgentVersion: "main-1", BinarySHA256: sha}, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	read()
	if serverVer == nil || *serverVer != "main-1" || serverSHA == nil || *serverSHA != sha {
		t.Fatalf("主实例的 Hello 应写服务器行：%v %v", serverVer, serverSHA)
	}
}
