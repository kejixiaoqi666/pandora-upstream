package service

// 节点 CA 存取（ca_store.go）的 PostgreSQL 集成测试：首次生成并封存、再次加载同一个、库里指纹与私钥、表不许改、换主密钥打不开。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"testing"

	"github.com/aegispanel/aegis/internal/module/fleet/repo"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// caEnv 是跑在回滚事务里的环境。
type caEnv struct {
	svc  *Service
	keys *crypto.Keys
	exec func(ctx context.Context, q string, args ...any) error
	row  func(ctx context.Context, q string, args ...any) *sql.Row
}

func caMasterKeys(t *testing.T, b byte) *crypto.Keys {
	t.Helper()
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func newCAEnv(t *testing.T) (*caEnv, context.Context) {
	t.Helper()
	d := testkit.DB(t)
	e := &caEnv{
		svc:  New(repo.New(d), tx.NewManager(d), nil),
		keys: caMasterKeys(t, 0x01),
		exec: func(ctx context.Context, q string, args ...any) error { return d.Conn(ctx).Exec(q, args...).Error },
		row:  func(ctx context.Context, q string, args ...any) *sql.Row { return d.Conn(ctx).Raw(q, args...).Row() },
	}
	return e, testkit.TxCtx(t, d)
}

// caSavepoint 在保存点里执行一条语句并返回它的错误，失败时回滚到保存点，外层事务照常可用。
func caSavepoint(t *testing.T, ctx context.Context, e *caEnv, q string, args ...any) error {
	t.Helper()
	if err := e.exec(ctx, "SAVEPOINT ca_sp"); err != nil {
		t.Fatal(err)
	}
	err := e.exec(ctx, q, args...)
	next := "RELEASE SAVEPOINT ca_sp"
	if err != nil {
		next = "ROLLBACK TO SAVEPOINT ca_sp"
	}
	if rerr := e.exec(ctx, next); rerr != nil {
		t.Fatal(rerr)
	}
	return err
}

func TestLoadOrCreateCAPG(t *testing.T) {
	e, ctx := newCAEnv(t)
	// 库里可能已有别的用例（或 serve）真提交的 CA：在本回滚事务里临时绕过守卫清掉，结束时随事务回滚
	for _, q := range []string{
		`SET LOCAL session_replication_role = replica`,
		`DELETE FROM node_ca`,
		`SET LOCAL session_replication_role = origin`,
	} {
		if err := e.exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	sealer, err := e.keys.Sealer()
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.svc.LoadOrCreateCA(ctx, sealer)
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.LoadOrCreateCA(ctx, sealer)
	if err != nil {
		t.Fatal(err)
	}
	if first.Fingerprint() != again.Fingerprint() || string(first.CertPEM()) != string(again.CertPEM()) {
		t.Fatal("第二次应加载同一个 CA")
	}
	var spki string
	var sealed []byte
	if err := e.row(ctx, `SELECT spki_sha256, key_sealed FROM node_ca`).Scan(&spki, &sealed); err != nil {
		t.Fatal(err)
	}
	if "sha256:"+spki != first.Fingerprint() {
		t.Fatalf("库里指纹 %s 与 CA %s 不一致", spki, first.Fingerprint())
	}
	sum := sha256.Sum256(first.Certificate().RawSubjectPublicKeyInfo)
	if spki != hex.EncodeToString(sum[:]) {
		t.Fatal("指纹不是 SPKI 的 SHA-256")
	}
	if len(sealed) == 0 {
		t.Fatal("私钥应封存存库")
	}
	if err := caSavepoint(t, ctx, e, `UPDATE node_ca SET spki_sha256 = spki_sha256`); err == nil {
		t.Fatal("node_ca 不许改")
	}

	// 换了主密钥打不开
	other, err := caMasterKeys(t, 0x02).Sealer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.LoadOrCreateCA(ctx, other); err == nil {
		t.Fatal("主密钥不对应报错")
	}
}
