package flesswire

import (
	"bytes"
	"encoding/hex"
	"testing"
	"time"
)

func fixtureDirectionClaims() DirectionClaims {
	var c DirectionClaims
	c.Direction, c.UserID, c.Generation = DirectionDown, 9901, 3
	for i := range c.Scope {
		c.Scope[i], c.SessionID[i], c.Nonce[i] = 1, 2, 3
	}
	c.IssuedAt, c.ExpiresAt = 1800000000, 1800000030
	return c
}

func TestDirectionTicketIndependentGolden(t *testing.T) {
	c := fixtureDirectionClaims()
	now := time.Unix(c.IssuedAt, 0)
	wire, err := encodeDirectionTicket("public-direction-fixture", c, now)
	if err != nil {
		t.Fatal(err)
	}
	// Node crypto.hkdfSync/createHmac 独立标准库计算，不从本编解码器生成期望。
	want, err := hex.DecodeString("01020101010101010101010101010101010100000000000026ad020202020202020202020202020202020000000000000003000000006b49d200000000006b49d21e03030303030303030303030303030303f03eeaed96f056c119717a9c2af14a447556bab578ce1d1a19d981ca594aa303")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wire, want) {
		t.Fatalf("票据向量不一致：%x", wire)
	}
	got, err := verifyDirectionTicket(want, "public-direction-fixture", c.Scope, now)
	if err != nil || got != c {
		t.Fatalf("票据读取=%v err=%v", got, err)
	}
}

func TestDirectionTicketRejectsTamperAndWrongCredential(t *testing.T) {
	c := fixtureDirectionClaims()
	now := time.Unix(c.IssuedAt, 0)
	wire, err := encodeDirectionTicket("public-direction-fixture", c, now)
	if err != nil {
		t.Fatal(err)
	}
	for i := range wire {
		changed := bytes.Clone(wire)
		changed[i] ^= 1
		if _, err := verifyDirectionTicket(changed, "public-direction-fixture", c.Scope, now); err == nil {
			t.Fatalf("篡改第%d字节仍通过认证", i)
		}
	}
	for _, bad := range [][]byte{nil, wire[:len(wire)-1], append(bytes.Clone(wire), 0)} {
		if _, err := verifyDirectionTicket(bad, "public-direction-fixture", c.Scope, now); err == nil {
			t.Fatal("错误长度仍被接受")
		}
	}
	if _, err := verifyDirectionTicket(wire, "changed-public-direction-fixture", c.Scope, now); err == nil {
		t.Fatal("重置口令后旧票据仍有效")
	}
	other := c.Scope
	other[0]++
	if _, err := verifyDirectionTicket(wire, "public-direction-fixture", other, now); err == nil {
		t.Fatal("跨服务票据仍有效")
	}
}

func TestDirectionTicketTimeAndClaimBounds(t *testing.T) {
	base := fixtureDirectionClaims()
	now := time.Unix(base.IssuedAt, 0)
	wire, err := encodeDirectionTicket("public-direction-fixture", base, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []int64{base.IssuedAt - 6, base.ExpiresAt, base.ExpiresAt + 1} {
		if _, err := verifyDirectionTicket(wire, "public-direction-fixture", base.Scope, time.Unix(at, 0)); err == nil {
			t.Fatal("票据时效校验无效")
		}
	}
	if _, err := verifyDirectionTicket(wire, "public-direction-fixture", base.Scope, time.Unix(base.IssuedAt-5, 0)); err != nil {
		t.Fatal("允许范围内时差被拒")
	}
	for name, change := range map[string]func(*DirectionClaims){
		"direction":     func(c *DirectionClaims) { c.Direction = 3 },
		"scope":         func(c *DirectionClaims) { c.Scope = [16]byte{} },
		"session":       func(c *DirectionClaims) { c.SessionID = [16]byte{} },
		"nonce":         func(c *DirectionClaims) { c.Nonce = [16]byte{} },
		"user":          func(c *DirectionClaims) { c.UserID = 0 },
		"generation":    func(c *DirectionClaims) { c.Generation = 0 },
		"up_generation": func(c *DirectionClaims) { c.Direction, c.Generation = DirectionUp, 2 },
		"lifetime":      func(c *DirectionClaims) { c.ExpiresAt = c.IssuedAt + 31 },
		"future":        func(c *DirectionClaims) { c.IssuedAt += 6 },
		"inverted":      func(c *DirectionClaims) { c.ExpiresAt = c.IssuedAt },
	} {
		t.Run(name, func(t *testing.T) {
			c := base
			change(&c)
			if _, err := encodeDirectionTicket("public-direction-fixture", c, now); err == nil {
				t.Fatal("非法票据参数被接受")
			}
		})
	}
	first, err := newDirectionID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := newDirectionID()
	if err != nil || first == second || first == [16]byte{} || second == [16]byte{} {
		t.Fatal("随机会话标识生成失败")
	}
}
