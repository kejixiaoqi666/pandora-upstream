package kernel

import (
	"errors"
	"github.com/aegispanel/nodeagent/kernel/base"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/meter"
)

// 按用户的在途连接表与原子流量计数，每个适配器一份（userSessions）。
//
// 解决两件事：
//
//  1. 删用户即断线。原先适配器只记 active（连接集合，不知道属于谁），DelUsers
//     只删用户表，已有连接、mux / QUIC 会话照常可用——用户到期、被封后长连接
//     能一直用下去。现在认证通过后按 (用户 ID, 凭据) 登记，被移出名单时在锁外
//     关掉他的全部连接。
//  2. 流量按周期计入（按用户 ID 与入口链式成员编号分开记，见 trafficKey）。原先 TCP 要到连接结束才把字节数加进 traffic 表，长连接
//     跨多少个上报周期都不计，进程被强杀就丢。现在转发每搬一块就原子累加到
//     用户的计数器上，SnapshotTraffic 随时取走增量。
//
// 认证与登记之间的竞态：连接先取 epoch（读请求之前），认证通过后带着它登记；
// 这期间该用户若被撤销过（revoked[key] > epoch），登记失败。撤销先从适配器的
// 用户表删、再到这里记号并关连接，所以「查到用户之后、登记之前」被删的连接
// 要么登记被拒，要么登记成功后被撤销关掉，不会漏网。

// sessionKey 是面板用户 ID。按 ID 而不是按凭据记：各协议存的凭据形态不一
// （口令哈希、派生密钥、槽位），按 ID 撤销最不容易漏。重置口令（同 ID 换
// UUID）时节点端先删旧、后加新：删旧按 ID 断掉这个用户的全部连接，新凭据加回
// 之后客户端重连即可——宁可多断，不能漏断。
type sessionKey = int64

// trafficKey 是流量计数的键：用户 ID 加入口链式成员（组 ID、编号；普通账号为空与 0）。连接登记与撤销仍只按用户 ID（sessionKey），
// 流量按成员分开记，面板按成员倍率计费。编号只在组内单调，删组重建后会重用，所以要带组 ID。
type trafficKey struct {
	id         int64
	chainGroup string
	chainCode  int
}

type userSessions struct {
	meter   *meter.Writer
	nodeID  string
	mu      sync.Mutex
	seq     uint64
	conns   map[sessionKey]map[*userSession]struct{}
	traffic map[trafficKey]*userCounter
	revoked map[sessionKey]revocation
	live    int
	// 旧代取样间隔内开过的短流，即使流量已经取走也算一次活动。
	openedSinceSample bool
}

type revocation struct {
	seq uint64
	at  time.Time
}

// userCounter 是一个用户的流量增量，转发直接对它原子累加。refs 是在用它的
// 连接数（mu 保护），为 0 时快照取走增量并把它从表里删掉（退役），map 不会只增不减。
//
// 退役之后仍可能有人往里加：SS / SS2022 的 UDP 上行在 hub 共用的读循环、慢路径 worker
// 里，会话收尾不等它们就 close，在途那一包的累加落在 refs 归 0、甚至退役之后，什么时候
// 加没有上限。这类路径用 addUp：先累加、再看 retired，看到已退役就在锁内把余额挪回表里
// 同一个键的计数器（见 addUp、rehome）。与上报周期无关，不靠时间余量。
type userCounter struct {
	up, down *atomic.Int64
	mapped   bool
	refs     int
	key      trafficKey
	// retired 只在快照的临界区里、从表里删掉之前置真，之后不再变回假；置真的计数器
	// refs 为 0，也不会再被 counterLocked 取到。
	retired atomic.Bool
}

// userSession 是一条已登记的连接（或一个 mux / QUIC 会话）。
type userSession struct {
	owner   *userSessions
	key     sessionKey
	counter *userCounter
	closers []io.Closer
	once    sync.Once
}

// errSessionRevoked：认证之后、登记之前，这个用户被移出了名单。
var errSessionRevoked = base.MarkConnError(base.ConnErrAuth, errors.New("用户已被移出名单"))

// revokedKeep 是撤销记号的保留时长：只用来挡「认证中」的连接，握手有 10 秒级
// 的截止时间，留 2 分钟足够。
const revokedKeep = 2 * time.Minute

// epoch 在读请求之前调用，登记时原样带回。
func (s *userSessions) epoch() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
}

// open 登记一条已认证的连接，closers 是被踢时要关的对象（通常是客户端连接）。
// 凭据被撤销或持久计数分配失败时返回 nil，调用方应断开。
func (s *userSessions) open(user core.User, epoch uint64, closers ...io.Closer) *userSession {
	key := user.ID
	s.mu.Lock()
	if r, ok := s.revoked[key]; ok && r.seq > epoch {
		s.mu.Unlock()
		return nil
	}
	counter := s.counterLocked(user)
	if counter == nil {
		s.mu.Unlock()
		return nil
	}
	if s.conns == nil {
		s.conns = make(map[sessionKey]map[*userSession]struct{})
	}
	set := s.conns[key]
	if set == nil {
		set = make(map[*userSession]struct{})
		s.conns[key] = set
	}
	sess := &userSession{owner: s, key: key, counter: counter, closers: closers}
	sess.counter.refs++
	set[sess] = struct{}{}
	s.live++
	s.openedSinceSample = true
	s.mu.Unlock()
	return sess
}

func (s *userSessions) counterLocked(user core.User) *userCounter {
	return s.counterAtLocked(trafficKey{id: user.ID, chainGroup: user.ChainGroup, chainCode: user.ChainCode})
}

func (s *userSessions) counterAtLocked(k trafficKey) *userCounter {
	if s.traffic == nil {
		s.traffic = make(map[trafficKey]*userCounter)
	}
	c := s.traffic[k]
	if c == nil {
		c = &userCounter{key: k}
		if s.meter == nil {
			c.up, c.down = new(atomic.Int64), new(atomic.Int64)
		} else {
			m, err := s.meter.Counter(meter.Key{Node: s.nodeID, ID: k.id, Group: k.chainGroup, Code: k.chainCode})
			if err != nil {
				slog.Error("无法分配持久计数，拒绝转发", "err", err)
				return nil
			}
			c.up, c.down, c.mapped = &m.Up, &m.Down, true
		}
		s.traffic[k] = c
	}
	return c
}

// close 注销。被踢的连接随后照样调它，只做一次。
func (sess *userSession) close() {
	if sess == nil {
		return
	}
	sess.once.Do(func() {
		s := sess.owner
		s.mu.Lock()
		if set := s.conns[sess.key]; set != nil {
			if _, ok := set[sess]; ok {
				delete(set, sess)
				s.live--
				if len(set) == 0 {
					delete(s.conns, sess.key)
				}
			}
		}
		sess.counter.refs--
		s.mu.Unlock()
	})
}

// up / down 是转发用的计数器。
func (sess *userSession) up() *atomic.Int64   { return sess.counter.up }
func (sess *userSession) down() *atomic.Int64 { return sess.counter.down }

// addUp 记一笔可能落在 close 之后的上行（SS / SS2022 UDP 的读循环与慢路径 worker）。
// 不丢也不重记：快照退役计数器的顺序是「retired 置真 → 从表里删 → Swap 取走」，这里是
// 「Add → 读 retired」，原子操作全序。读到假，说明置真排在这次读之后，Add 更在 Swap 之前，
// 这笔已被那次快照带走；读到真，就由 rehome 在锁内把剩下的挪走。每个字节只会被一次
// Swap 取走（快照的或某次 rehome 的），所以不会重记。
func (sess *userSession) addUp(n int64) {
	c := sess.counter
	c.up.Add(n)
	if !c.mapped && c.retired.Load() {
		sess.owner.rehome(c)
	}
}

// relay 在这条会话上做双向转发，字节数随搬随记到用户计数器上。opt 里的
// Up / Down 由这里填。
func (sess *userSession) relay(client, upstream core.RelayStream, opt core.RelayOptions) {
	opt.Up, opt.Down = sess.up(), sess.down()
	core.Relay(client, upstream, opt)
}

// retain 取一个用户的计数器并占住它（快照不会删正在用的计数器），用完 release。
// 给 mux 子流这类不单独登记会话、但要随搬随计的转发。返回 nil 时不能转发。
func (s *userSessions) retain(user core.User) *userCounter {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.counterLocked(user)
	if c == nil {
		return nil
	}
	c.refs++
	s.openedSinceSample = true
	return c
}

func (s *userSessions) release(c *userCounter) {
	s.mu.Lock()
	c.refs--
	s.mu.Unlock()
}

// add 记一笔不走 Relay 的流量（UDP 逐包、mux 子流）。累加与取计数器在同一个临界区里：
// 解锁之后再加，快照可能恰好在两步中间把 refs=0 的计数器删掉，这笔就永远不上报。
func (s *userSessions) add(user core.User, up, down int64) {
	if up == 0 && down == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.counterLocked(user)
	// 逐包路径已在 open 时分配过同一个键，退役后 Writer 仍保留映射。
	if c == nil {
		return
	}
	if up != 0 {
		c.up.Add(up)
	}
	if down != 0 {
		c.down.Add(down)
	}
}

// rehome 把已退役计数器 c 的余额挪到表里同一个键的计数器上（没有就新建），用 Swap
// 取余额、不按调用方的 n 再加。表里的计数器只在 mu 里退役，挪进去的这时还在表里，
// 下一次快照照常上报。
func (s *userSessions) rehome(c *userCounter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	up, down := c.up.Swap(0), c.down.Swap(0)
	if up == 0 && down == 0 {
		return // 已被快照或别的 rehome 取走
	}
	to := s.counterAtLocked(c.key)
	to.up.Add(up)
	to.down.Add(down)
}

// snapshot 取走全部用户的增量。
func (s *userSessions) snapshot() []core.UserTraffic {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]core.UserTraffic, 0, len(s.traffic))
	for k, c := range s.traffic {
		if c.refs == 0 {
			// 没有连接在用了，退役：先置 retired、再删、再 Swap，顺序不能换（见 addUp）。
			// 置真之后还来的累加由 addUp 挪回表里。
			c.retired.Store(true)
			delete(s.traffic, k)
		}
		if c.mapped {
			continue
		} // 会话循环直接读累计值，只有回执推进水位。
		up, down := c.up.Swap(0), c.down.Swap(0)
		if up != 0 || down != 0 {
			out = append(out, core.UserTraffic{ID: k.id, ChainCode: k.chainCode, ChainGroup: k.chainGroup, Upload: up, Download: down})
		}
	}
	return out
}

// revoke 撤销这些用户并关掉他们的全部连接（锁外关）。ids 是适配器刚从自己用户表
// 里删掉的用户 ID。
func (s *userSessions) revoke(ids []int64) {
	if len(ids) == 0 {
		return
	}
	var victims []*userSession
	now := time.Now()
	s.mu.Lock()
	if s.revoked == nil {
		s.revoked = make(map[sessionKey]revocation)
	}
	for _, key := range ids {
		s.seq++
		s.revoked[key] = revocation{seq: s.seq, at: now}
		for sess := range s.conns[key] {
			victims = append(victims, sess)
		}
		if set := s.conns[key]; set != nil {
			s.live -= len(set)
			delete(s.conns, key)
		}
	}
	if len(s.revoked) > 1024 {
		for key, r := range s.revoked {
			if now.Sub(r.at) > revokedKeep {
				delete(s.revoked, key)
			}
		}
	}
	s.mu.Unlock()
	for _, sess := range victims {
		for _, c := range sess.closers {
			if c != nil {
				closeAbruptly(c)
			}
		}
	}
}

// closeAbruptly 是踢人用的关闭：带安全层的连接（TLS / REALITY，有 NetConn）先关
// 底层 TCP 再关外层。外层 Close 会先写一条 close_notify（带 5 秒写截止）：对端不读
// 时每条连接卡满 5 秒、逐条串行；Vision 直通之后这条加密告警还会落进裸流，被对端
// 当成内层数据。被踢的连接不需要体面收尾。
func closeAbruptly(c io.Closer) {
	if nc, ok := c.(interface{ NetConn() net.Conn }); ok {
		if under := nc.NetConn(); under != nil {
			_ = under.Close()
		}
	}
	_ = c.Close()
}

// liveCount 是已登记、还没结束的会话数（关停排空等它归零）。
func (s *userSessions) liveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live
}

// sessionTracker 由有用户连接表的适配器实现：关停排空看它的在途会话数，
// 测试据此断言连接已释放。
type sessionTracker interface {
	userSessionTable() *userSessions
}

// liveSessionsOf 是适配器当前已登记的在途会话数；没有连接表的适配器返回 0。
func liveSessionsOf(a Adapter) int {
	switch v := a.(type) {
	case sessionTracker:
		return v.userSessionTable().liveCount()
	case interface{ innerAdapter() Adapter }:
		return liveSessionsOf(v.innerAdapter())
	}
	return 0
}
