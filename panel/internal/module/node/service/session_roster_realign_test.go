package service

// 节点从配置里拿掉再加回时的名单对齐（realignRostersLocked、needFull）。
// rosterPeer 照节点端（pdnd/node）的做法收消息：配置里没有的节点连名单一起丢（removeNode，占位节点同样删），
// 全量直接装（节点不在时建占位节点存着），增量只在本地正是起点版本时打，否则回 version_mismatch。
// 用例断言排队的消息种类与顺序，最后断言节点端手里正是面板算出的最新名单。增量开、关两种会话各跑一遍。

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
)

// rosterPeer 是节点端名单状态的最小模型。
type rosterPeer struct {
	// users 是节点 → 手里的名单版本；没有键 = 节点端没有这个节点（连名单）
	users map[uuid.UUID]string
}

// recv 收一条消息，返回节点端会回的名单回执（配置没有回执，返回 nil）。
func (p *rosterPeer) recv(o Outbound) *UsersAck {
	switch o.Kind {
	case OutConfig:
		in := map[uuid.UUID]bool{}
		for _, d := range o.Config.Nodes {
			in[d.NodeID] = true
		}
		for id := range p.users {
			if !in[id] {
				delete(p.users, id)
			}
		}
	case OutUsersFull:
		p.users[o.Roster.NodeID] = o.Roster.Version
		return &UsersAck{NodeID: o.Roster.NodeID, Version: o.Roster.Version, OK: true}
	case OutUsersDelta:
		id := o.Roster.NodeID
		if v, ok := p.users[id]; !ok || v != o.DeltaFrom {
			return &UsersAck{NodeID: id, Version: o.Roster.Version, ReasonCode: "version_mismatch"}
		}
		p.users[id] = o.Roster.Version
		return &UsersAck{NodeID: id, Version: o.Roster.Version, OK: true}
	}
	return nil
}

// deliver 把队列里现有的消息依次交给节点端，回执先扣着（在途），返回消息与回执。
func (p *rosterPeer) deliver(s *Session) ([]Outbound, []UsersAck) {
	msgs := pending(s)
	var acks []UsersAck
	for _, o := range msgs {
		if a := p.recv(o); a != nil {
			acks = append(acks, *a)
		}
	}
	return msgs, acks
}

// sync 交付队列里的消息并立即送回回执，直到队列空（失败回执引出的全量也一并交付）。
func (p *rosterPeer) sync(t *testing.T, s *Session) {
	t.Helper()
	for range 10 {
		msgs, acks := p.deliver(s)
		for _, a := range acks {
			s.HandleUsersAck(a)
		}
		if len(msgs) == 0 {
			return
		}
	}
	t.Fatal("队列一直不空")
}

// kinds 把消息列成「种类:节点名单版本」，便于断言顺序。
func kinds(msgs []Outbound) []string {
	out := make([]string, 0, len(msgs))
	for _, o := range msgs {
		switch o.Kind {
		case OutConfig:
			out = append(out, "config")
		case OutUsersFull:
			out = append(out, "full:"+o.Roster.Version)
		case OutUsersDelta:
			out = append(out, "delta:"+o.Roster.Version)
		default:
			out = append(out, fmt.Sprint(o.Kind))
		}
	}
	return out
}

func wantKinds(t *testing.T, what string, msgs []Outbound, want ...string) {
	t.Helper()
	if got := kinds(msgs); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s：排队 %v，期望 %v", what, got, want)
	}
}

// 名单够大，变一两个用户时增量比全量小，开了增量的会话才真会发增量。
var (
	realignV1 = mkRoster(nodeA, "v1", 1, 2, 4, 5)
	realignV2 = mkRoster(nodeA, "v2", 1, 3, 4, 5)
	realignV3 = mkRoster(nodeA, "v3", 1, 3, 4, 5, 6)
	realignW1 = mkRoster(nodeB, "w1", 7)
	realignA  = mkDoc(nodeA, 'a')
	realignB  = mkDoc(nodeB, 'b')
)

// realignCase 是一次拿掉再加回的场景：开好会话（nodeA 名单 v1、nodeB 名单 w1，节点端都已对齐）后交给 run。
type realignCase struct {
	t     *testing.T
	m     *Sessions
	s     *Session
	peer  *rosterPeer
	delta bool
}

// eachDeltaMode 对增量开、关两种会话各跑一遍 run。
func eachDeltaMode(t *testing.T, run func(t *testing.T, c *realignCase)) {
	for _, delta := range []bool{true, false} {
		t.Run(fmt.Sprintf("delta=%v", delta), func(t *testing.T) {
			b := newFakeBackend()
			b.setConfigs(rosterServerID, []NodeConfigDoc{realignA, realignB})
			b.setRosters(rosterServerID, []NodeRoster{realignV1, realignW1})
			h := Hello{
				AppliedConfigs: map[uuid.UUID]string{nodeA: realignA.SHA256, nodeB: realignB.SHA256},
				AppliedUsers:   map[uuid.UUID]string{nodeA: realignV1.Version, nodeB: realignW1.Version},
			}
			if delta {
				h.Features = []string{FeatureUsersDelta}
			}
			m, s := openRosterSession(t, b, h)
			peer := &rosterPeer{users: map[uuid.UUID]string{nodeA: realignV1.Version, nodeB: realignW1.Version}}
			for _, o := range pending(s) {
				if o.Kind != OutWelcome {
					t.Fatalf("对齐的 Hello 只应排 Welcome，还有 %v", kinds([]Outbound{o}))
				}
			}
			run(t, &realignCase{t: t, m: m, s: s, peer: peer, delta: delta})
		})
	}
}

func (c *realignCase) config(docs ...NodeConfigDoc) { c.s.applyConfig(c.m.seq.Add(1), docs) }

// rosters 交一次名单计算的结果：nodeA 为 a，nodeB 一直是 w1。
func (c *realignCase) rosters(a NodeRoster) {
	c.s.applyRosters(c.m.seq.Add(1), []NodeRoster{a, realignW1})
}

// settled 交付到队列空，断言节点端 nodeA 手里是 want；再算一遍同样的名单，断言什么都不再发。
func (c *realignCase) settled(want NodeRoster) {
	c.t.Helper()
	c.peer.sync(c.t, c.s)
	if got := c.peer.users[nodeA]; got != want.Version {
		c.t.Fatalf("节点端 nodeA 的名单是 %q，期望 %q（空 = 全体用户认证失败）", got, want.Version)
	}
	c.rosters(want)
	if msgs := pending(c.s); len(msgs) != 0 {
		c.t.Fatalf("名单没变不应再发，得 %v", kinds(msgs))
	}
}

// 名单没变：加回来跟在配置后面补一份全量；拿掉期间迟到的旧回执不能省掉它。
func TestConfigDropThenBackResendsFull(t *testing.T) {
	eachDeltaMode(t, func(t *testing.T, c *realignCase) {
		c.config(realignB)
		msgs, _ := c.peer.deliver(c.s)
		wantKinds(t, "拿掉 nodeA", msgs, "config")
		c.s.HandleUsersAck(UsersAck{NodeID: nodeA, Version: realignV1.Version, OK: true})

		c.config(realignA, realignB)
		msgs, _ = c.peer.deliver(c.s)
		wantKinds(t, "加回 nodeA", msgs, "config", "full:u1-v1")
		c.settled(realignV1)
	})
}

// 确认 v1 → 拿掉（已出队）→ 拿掉期间名单变 v2（没出队）→ 加回 → 迟到的 ok(v1) → 名单回到 v1。
// 加回排的全量不能被「回到已确认版本」撤掉。
func TestDropBackLateAckThenRevertKeepsFull(t *testing.T) {
	eachDeltaMode(t, func(t *testing.T, c *realignCase) {
		c.config(realignB)
		c.peer.sync(t, c.s)
		c.rosters(realignV2)
		c.config(realignA, realignB)
		c.s.HandleUsersAck(UsersAck{NodeID: nodeA, Version: realignV1.Version, OK: true})
		c.rosters(realignV1)
		msgs, acks := c.peer.deliver(c.s)
		wantKinds(t, "加回后回到 v1", msgs, "config", "full:u1-v1")
		for _, a := range acks {
			c.s.HandleUsersAck(a)
		}
		c.settled(realignV1)
	})
}

// 拿掉（已出队）→ 加回、全量 v1 排着 → 迟到的 ok(v1) → v1→v2→v1。
// 全量出队前每次变化都还是全量，既不降成增量，也不被撤掉。
func TestDropBackLateAckThenFlipFlopKeepsFull(t *testing.T) {
	eachDeltaMode(t, func(t *testing.T, c *realignCase) {
		c.config(realignB)
		c.peer.sync(t, c.s)
		c.config(realignA, realignB)
		c.s.HandleUsersAck(UsersAck{NodeID: nodeA, Version: realignV1.Version, OK: true})
		c.rosters(realignV2)
		c.rosters(realignV1)
		msgs, acks := c.peer.deliver(c.s)
		wantKinds(t, "加回后 v1→v2→v1", msgs, "config", "full:u1-v1")
		for _, a := range acks {
			c.s.HandleUsersAck(a)
		}
		c.settled(realignV1)
	})
}

// 拿掉期间名单变了、没出队就加回：补的是最新的 v2（不是上次发出的 v1），而且排在这次配置后面。
func TestDropBackSendsLatestAfterConfig(t *testing.T) {
	eachDeltaMode(t, func(t *testing.T, c *realignCase) {
		c.config(realignB)
		c.peer.sync(t, c.s)
		c.rosters(realignV2)
		c.config(realignA, realignB)
		msgs, acks := c.peer.deliver(c.s)
		wantKinds(t, "加回", msgs, "config", "full:u1-v2")
		for _, a := range acks {
			c.s.HandleUsersAck(a)
		}
		c.settled(realignV2)
	})
}

// 加回的全量出队前名单又变：排的是全量（节点端是空的，没有增量起点）；
// 全量出队并确认之后，下一次变化恢复按增量走（开了增量时）。
func TestDropBackNextChangeIsFullUntilConfirmed(t *testing.T) {
	eachDeltaMode(t, func(t *testing.T, c *realignCase) {
		c.config(realignB)
		c.peer.sync(t, c.s)
		c.config(realignA, realignB)
		c.rosters(realignV2)
		msgs, acks := c.peer.deliver(c.s)
		wantKinds(t, "加回后变 v2", msgs, "config", "full:u1-v2")
		for _, a := range acks {
			c.s.HandleUsersAck(a)
		}
		c.rosters(realignV3)
		next := "full:u1-v3"
		if c.delta {
			next = "delta:u1-v3"
		}
		msgs, _ = c.peer.deliver(c.s)
		wantKinds(t, "确认后再变", msgs, next)
		c.s.HandleUsersAck(UsersAck{NodeID: nodeA, Version: realignV3.Version, OK: true})
		c.settled(realignV3)
	})
}

// 已有待发名单时被拿掉：没发出的名单撤掉，只发配置；加回再补最新的全量。
func TestDropWithPendingRosterThenBack(t *testing.T) {
	eachDeltaMode(t, func(t *testing.T, c *realignCase) {
		c.rosters(realignV2)
		c.config(realignB)
		msgs, _ := c.peer.deliver(c.s)
		wantKinds(t, "拿掉时撤掉待发名单", msgs, "config")
		c.config(realignA, realignB)
		msgs, acks := c.peer.deliver(c.s)
		wantKinds(t, "加回", msgs, "config", "full:u1-v2")
		for _, a := range acks {
			c.s.HandleUsersAck(a)
		}
		c.settled(realignV2)
	})
}

// 拿掉期间发出的全量只落进节点端的占位节点：它的 ok 回执不算补上，之后的变化仍是全量；
// 另一份不含该节点的配置删掉占位节点后加回，照样补全量。
func TestDropPlaceholderFullDoesNotCount(t *testing.T) {
	eachDeltaMode(t, func(t *testing.T, c *realignCase) {
		c.config(realignB)
		c.peer.sync(t, c.s)
		c.rosters(realignV2)
		msgs, acks := c.peer.deliver(c.s)
		wantKinds(t, "拿掉期间变 v2", msgs, "full:u1-v2")
		for _, a := range acks {
			c.s.HandleUsersAck(a)
		}
		c.rosters(realignV3)
		msgs, _ = c.peer.deliver(c.s)
		wantKinds(t, "拿掉期间再变", msgs, "full:u1-v3")
		c.config(mkDoc(nodeB, 'c'))
		c.peer.sync(t, c.s)
		if _, ok := c.peer.users[nodeA]; ok {
			t.Fatal("不含 nodeA 的配置应删掉占位节点")
		}
		c.config(realignA, mkDoc(nodeB, 'c'))
		msgs, acks = c.peer.deliver(c.s)
		wantKinds(t, "加回", msgs, "config", "full:u1-v3")
		for _, a := range acks {
			c.s.HandleUsersAck(a)
		}
		c.settled(realignV3)
	})
}

// Hello 报了 nodeA 的名单版本、却没报它的配置（节点端没有这个入站）：配置加进来时名单还没算过，
// 不能凭 Hello 的版本当节点已有，第一次名单计算就发全量。
func TestHelloUsersWithoutConfigGetsFull(t *testing.T) {
	b := newFakeBackend()
	b.setConfigs(rosterServerID, []NodeConfigDoc{realignA})
	b.setRosters(rosterServerID, []NodeRoster{realignV1})
	_, s := openRosterSession(t, b, Hello{
		Features:     []string{FeatureUsersDelta},
		AppliedUsers: map[uuid.UUID]string{nodeA: realignV1.Version},
	})
	var got []Outbound
	for _, o := range pending(s) {
		if o.Kind != OutWelcome {
			got = append(got, o)
		}
	}
	wantKinds(t, "建流对齐", got, "config", "full:u1-v1")
}

// 拿掉时会话里还没有 nodeA 的名单状态（名单还没算到它）：拿掉期间才建的状态收了占位节点的 ok 回执，
// 加回时也得当节点端什么都没有，之后的变化仍是全量，不从占位节点那一版打增量。
func TestDropBackStateCreatedWhileAbsent(t *testing.T) {
	b := newFakeBackend()
	b.setConfigs(rosterServerID, []NodeConfigDoc{realignA, realignB})
	b.setRosters(rosterServerID, []NodeRoster{realignW1})
	m, s := openRosterSession(t, b, Hello{
		Features:       []string{FeatureUsersDelta},
		AppliedConfigs: map[uuid.UUID]string{nodeA: realignA.SHA256, nodeB: realignB.SHA256},
		AppliedUsers:   map[uuid.UUID]string{nodeB: realignW1.Version},
	})
	peer := &rosterPeer{users: map[uuid.UUID]string{nodeB: realignW1.Version}}
	c := &realignCase{t: t, m: m, s: s, peer: peer, delta: true}
	peer.sync(t, s)

	c.config(realignB)
	peer.sync(t, s)
	c.rosters(realignV1)
	msgs, _ := peer.deliver(s)
	wantKinds(t, "拿掉期间第一次算到 nodeA", msgs, "full:u1-v1")
	s.HandleUsersAck(UsersAck{NodeID: nodeA, Version: realignV1.Version, OK: true})
	docB2 := mkDoc(nodeB, 'c')
	c.config(docB2)
	peer.sync(t, s)

	c.config(realignA, docB2)
	c.rosters(realignV2)
	msgs, acks := peer.deliver(s)
	wantKinds(t, "加回后变 v2", msgs, "config", "full:u1-v2")
	for _, a := range acks {
		s.HandleUsersAck(a)
	}
	c.settled(realignV2)
}

// 名单状态在节点被拿掉期间才建（只经过加回、没经过拿掉）：加回之后、全量出队之前，占位节点那份全量的迟到 ok 回执
// 不能写回确认版本；否则名单 v1→v2→v1 时加回排的全量被当成「节点已有」撤掉，节点端又是空名单。
func TestDropBackStateCreatedWhileAbsentLateAck(t *testing.T) {
	for _, delta := range []bool{true, false} {
		t.Run(fmt.Sprintf("delta=%v", delta), func(t *testing.T) {
			b := newFakeBackend()
			b.setConfigs(rosterServerID, []NodeConfigDoc{realignA, realignB})
			b.setRosters(rosterServerID, []NodeRoster{realignW1})
			h := Hello{
				AppliedConfigs: map[uuid.UUID]string{nodeA: realignA.SHA256, nodeB: realignB.SHA256},
				AppliedUsers:   map[uuid.UUID]string{nodeB: realignW1.Version},
			}
			if delta {
				h.Features = []string{FeatureUsersDelta}
			}
			m, s := openRosterSession(t, b, h)
			peer := &rosterPeer{users: map[uuid.UUID]string{nodeB: realignW1.Version}}
			c := &realignCase{t: t, m: m, s: s, peer: peer, delta: delta}
			peer.sync(t, s)

			c.config(realignB)
			peer.sync(t, s)
			c.rosters(realignV1)
			msgs, acks := peer.deliver(s)
			wantKinds(t, "拿掉期间第一次算到 nodeA", msgs, "full:u1-v1")

			c.config(realignA, realignB)
			for _, a := range acks {
				s.HandleUsersAck(a) // 占位节点那份全量的回执，到得晚
			}
			c.rosters(realignV2)
			c.rosters(realignV1)
			msgs, acks = peer.deliver(s)
			wantKinds(t, "加回后 v1→v2→v1", msgs, "config", "full:u1-v1")
			for _, a := range acks {
				s.HandleUsersAck(a)
			}
			c.settled(realignV1)
		})
	}
}
