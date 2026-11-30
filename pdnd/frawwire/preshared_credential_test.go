package frawwire

import (
	"context"
	"crypto/sha256"
	"strings"
	"testing"
	"time"
)

func TestPresharedPrepareRejectsStaleAuthentication(t *testing.T) {
	users := &presharedUsers{password: "public-new-credential"}
	r, opts := registryFixture(t, users)
	old := sha256.Sum256([]byte("public-old-credential"))
	ctx := context.WithValue(t.Context(), signalCredentialKey{}, old)
	if wire, err := r.Prepare(ctx, "public-user-fixture", strings.Repeat("02", 16), "controlled", time.Minute, opts); err == nil || len(wire) != 0 {
		t.Fatal("旧认证快照取得新凭据的描述")
	}
	r.mu.Lock()
	active, entries := r.active, len(r.entries)
	r.mu.Unlock()
	if active != 0 || entries != 0 {
		t.Fatal("旧认证失败仍分配准备表名额")
	}
	current := sha256.Sum256([]byte(users.password))
	ctx = context.WithValue(t.Context(), signalCredentialKey{}, current)
	if _, err := r.Prepare(ctx, "public-user-fixture", strings.Repeat("02", 16), "controlled", time.Minute, opts); err != nil {
		t.Fatal("当前认证未恢复：", err)
	}
}
