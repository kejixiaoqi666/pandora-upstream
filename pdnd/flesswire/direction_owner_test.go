package flesswire

import (
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func ownerFixture(t *testing.T) (*directionOwner, DirectionClaims, time.Time) {
	t.Helper()
	claims := fixtureDirectionClaims()
	claims.Generation = 1
	now := time.Unix(claims.IssuedAt, 0)
	owner, err := newDirectionOwner(claims.Scope)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.close)
	return owner, claims, now
}

func ownerTicket(t *testing.T, claims DirectionClaims, now time.Time) []byte {
	t.Helper()
	wire, err := encodeDirectionTicket("public-direction-fixture", claims, now)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func ownerPipe(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() { _ = left.Close(); _ = right.Close() })
	return left, right
}

func assertDirectionClosed(t *testing.T, conn net.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, err := conn.Read(make([]byte, 1))
	if err == nil {
		t.Fatal("方向连接仍有效")
	}
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("连接未主动关闭")
	}
}

func TestDirectionOwnerPairsAndReplacesOnlyNextDownlink(t *testing.T) {
	o, c, now := ownerFixture(t)
	down, downRemote := ownerPipe(t)
	pair, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, down, now)
	if err != nil {
		t.Fatal(err)
	}
	c.Direction, c.Nonce[0] = DirectionUp, 4
	up, upRemote := ownerPipe(t)
	if got, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionUp, up, now); err != nil || got != pair {
		t.Fatal("上下行未配对")
	}
	c.Direction, c.Generation, c.Nonce[0] = DirectionDown, 3, 5
	replacement, replacementRemote := ownerPipe(t)
	if _, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, replacement, now); err == nil {
		t.Fatal("跳代被接受")
	}
	c.Generation = 2
	if got, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, replacement, now); err != nil || got != pair {
		t.Fatal("下一代下行被拒绝")
	}
	assertDirectionClosed(t, downRemote)
	o.detach(pair, DirectionDown, down, now)
	o.mu.Lock()
	if pair.down != replacement || pair.up != up {
		t.Error("旧路径退出破坏了新连接")
	}
	o.mu.Unlock()
	o.detach(pair, DirectionUp, up, now)
	assertDirectionClosed(t, replacementRemote)
	assertDirectionClosed(t, upRemote)
	if len(o.sessions) != 0 || len(o.perUser) != 0 {
		t.Fatal("上行退出后资源未释放")
	}
}

func TestDirectionOwnerConsumesNonceAtomically(t *testing.T) {
	o, c, now := ownerFixture(t)
	wire := ownerTicket(t, c, now)
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		left, _ := ownerPipe(t)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := o.admit(wire, "public-direction-fixture", DirectionDown, left, now); err == nil {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("同一票据接受%d次", accepted.Load())
	}
	left, _ := ownerPipe(t)
	if _, err := o.admit(wire, "public-direction-fixture", DirectionUp, left, now); err == nil {
		t.Fatal("方向不匹配仍被接受")
	}
	other := c
	other.UserID++
	other.Direction, other.Nonce[0] = DirectionUp, 7
	pair, err := o.admit(ownerTicket(t, other, now), "public-direction-fixture", DirectionUp, left, now)
	if err != nil {
		t.Fatal(err)
	}
	if pair.key.user != other.UserID || len(o.sessions) != 2 {
		t.Fatal("跨用户会话发生配对")
	}
}

func TestDirectionOwnerExpiryRevocationAndBounds(t *testing.T) {
	o, c, now := ownerFixture(t)
	for i := range directionSessionsPerUser {
		c.SessionID[0], c.Nonce[0] = byte(i+1), byte(i+1)
		conn, _ := ownerPipe(t)
		if _, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, conn, now); err != nil {
			t.Fatal(err)
		}
	}
	c.SessionID[0], c.Nonce[0] = 100, 100
	conn, _ := ownerPipe(t)
	if _, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, conn, now); err == nil {
		t.Fatal("每用户配对名额未生效")
	}
	o.sweep(now.Add(30 * time.Second))
	if len(o.sessions) != 0 || len(o.nonces) != 0 || len(o.perUser) != 0 {
		t.Fatal("过期后表未清空")
	}
	c.IssuedAt, c.ExpiresAt = now.Add(31*time.Second).Unix(), now.Add(61*time.Second).Unix()
	freshNow := now.Add(31 * time.Second)
	pair, err := o.admit(ownerTicket(t, c, freshNow), "public-direction-fixture", DirectionDown, conn, freshNow)
	if err != nil {
		t.Fatal(err)
	}
	o.revoke(c.UserID)
	if o.sessions[pair.key] != nil {
		t.Fatal("撤销后仍留会话")
	}
	// 撤销不能清空未过期nonce，否则同票据可以再次进入。
	if _, err := o.admit(ownerTicket(t, c, freshNow), "public-direction-fixture", DirectionDown, conn, freshNow); err == nil {
		t.Fatal("撤销后重放被接受")
	}
	o.close()
	c.Nonce[1]++
	if _, err := o.admit(ownerTicket(t, c, freshNow), "public-direction-fixture", DirectionDown, conn, freshNow); err == nil {
		t.Fatal("关闭owner仍接受新路径")
	}
}

func TestDirectionOwnerNeverRecreatesEndedSession(t *testing.T) {
	o, c, now := ownerFixture(t)
	c.Direction = DirectionUp
	conn, _ := ownerPipe(t)
	pair, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionUp, conn, now)
	if err != nil {
		t.Fatal(err)
	}
	o.detach(pair, DirectionUp, conn, now)
	// 新nonce和重新签发的有效MAC不能让已结束会话重建并重复提交业务。
	c.Nonce[0]++
	next, _ := ownerPipe(t)
	if _, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionUp, next, now); err == nil {
		t.Fatal("已结束逻辑会话被新票据重建")
	}
}

func TestDirectionOwnerPrepareFailureKeepsOldPathAndNonce(t *testing.T) {
	o, c, now := ownerFixture(t)
	old, _ := ownerPipe(t)
	pair, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, old, now)
	if err != nil {
		t.Fatal(err)
	}
	c.Generation, c.Nonce[0] = 2, 8
	wire := ownerTicket(t, c, now)
	next, _ := ownerPipe(t)
	if _, err := o.admitChecked(wire, "public-direction-fixture", DirectionDown, next, now, func(*directionPair) error { return errDirectionTicket }); err == nil {
		t.Fatal("失败的恢复边界仍提交路径")
	}
	if pair.down != old || pair.generation != 1 {
		t.Fatal("失败准入修改了旧路径")
	}
	if _, err := o.admit(wire, "public-direction-fixture", DirectionDown, next, now); err != nil {
		t.Fatal("失败准入消费了nonce")
	}
}

func TestDirectionOwnerGlobalCapacityAndTombstoneBudget(t *testing.T) {
	o, c, now := ownerFixture(t)
	for i := range directionSessionsMax {
		c.UserID = int64(i + 1)
		conn, _ := ownerPipe(t)
		if _, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, conn, now); err != nil {
			t.Fatal(err)
		}
	}
	c.UserID++
	conn, _ := ownerPipe(t)
	if _, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, conn, now); err == nil {
		t.Fatal("全局会话容量无限")
	}
	o.sweep(now.Add(30 * time.Second))
	for i := range directionRetiredMax {
		key := directionSessionKey{user: int64(i + 1)}
		o.retired[key] = now.Add(time.Minute)
	}
	c.IssuedAt, c.ExpiresAt = now.Add(31*time.Second).Unix(), now.Add(61*time.Second).Unix()
	if _, err := o.admit(ownerTicket(t, c, now.Add(31*time.Second)), "public-direction-fixture", DirectionDown, conn, now.Add(31*time.Second)); err == nil {
		t.Fatal("墓碑容量满仍允许创建")
	}
}

func TestDirectionOwnerRejectsCredentialChangeWithinPair(t *testing.T) {
	o, c, now := ownerFixture(t)
	conn, _ := ownerPipe(t)
	if _, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, conn, now); err != nil {
		t.Fatal(err)
	}
	c.Direction, c.Nonce[0] = DirectionUp, 9
	wire, err := encodeDirectionTicket("changed-public-direction-fixture", c, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.admit(wire, "changed-public-direction-fixture", DirectionUp, conn, now); err == nil {
		t.Fatal("不同凭据代的路径被拼到旧会话")
	}
}

// 一个用户用满自己的 nonce 或墓碑份额只拒他自己，别的用户照常准入。
func TestDirectionOwnerPerUserBudgetsRejectOnlyThatUser(t *testing.T) {
	other := func(t *testing.T, o *directionOwner, c DirectionClaims, now time.Time) {
		t.Helper()
		c.UserID, c.SessionID[0], c.Nonce[0], c.Generation = 2, 200, 200, 1
		c.IssuedAt, c.ExpiresAt = now.Unix(), now.Unix()+30
		conn, _ := ownerPipe(t)
		if _, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, conn, now); err != nil {
			t.Fatal("别的用户被拒")
		}
	}
	t.Run("nonce", func(t *testing.T) {
		o, c, now := ownerFixture(t)
		// 同一会话的下行一代代迁移，每一代一张新票据
		admitGen := func(gen int) error {
			c.Generation = uint64(gen)
			c.Nonce[0], c.Nonce[1] = byte(gen), byte(gen>>8)
			conn, _ := ownerPipe(t)
			_, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, conn, now)
			return err
		}
		for gen := 1; gen <= directionNoncesPerUser; gen++ {
			if err := admitGen(gen); err != nil {
				t.Fatalf("第 %d 代: %v", gen, err)
			}
		}
		if admitGen(directionNoncesPerUser+1) == nil {
			t.Fatal("每用户 nonce 份额未生效")
		}
		other(t, o, c, now)
	})
	t.Run("tombstone", func(t *testing.T) {
		o, c, now := ownerFixture(t)
		// 开一个会话就结束，留下墓碑；每 256 个把时间推过票据有效期，nonce 份额不先满
		for i := range directionRetiredPerUser {
			if i > 0 && i%256 == 0 {
				now = now.Add(31 * time.Second)
			}
			c.IssuedAt, c.ExpiresAt = now.Unix(), now.Unix()+30
			c.SessionID[0], c.SessionID[1], c.Nonce[0], c.Nonce[1] = byte(i), byte(i>>8), byte(i), byte(i>>8)
			conn, _ := ownerPipe(t)
			pair, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, conn, now)
			if err != nil {
				t.Fatalf("第 %d 个会话: %v", i, err)
			}
			o.end(pair)
		}
		now = now.Add(31 * time.Second)
		o.sweep(now)
		if len(o.nonces) != 0 || len(o.retired) != directionRetiredPerUser {
			t.Fatalf("nonce %d 条、墓碑 %d 条", len(o.nonces), len(o.retired))
		}
		c.IssuedAt, c.ExpiresAt = now.Unix(), now.Unix()+30
		c.SessionID[0], c.SessionID[1], c.Nonce[0], c.Nonce[1] = 0xff, 0xff, 0xff, 0xff
		conn, _ := ownerPipe(t)
		if _, err := o.admit(ownerTicket(t, c, now), "public-direction-fixture", DirectionDown, conn, now); err == nil {
			t.Fatal("每用户墓碑份额未生效")
		}
		other(t, o, c, now)
		// 墓碑到期后本用户恢复
		now = now.Add(31 * time.Minute)
		o.sweep(now)
		if len(o.userRetired) != 0 || len(o.userNonces) != 0 {
			t.Fatalf("计数没随表清空: %v %v", o.userRetired, o.userNonces)
		}
	})
}
