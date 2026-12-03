package flesswire

import (
	"crypto/sha256"
	"math"
	"net"
	"sync"
	"time"
)

// 票据 nonce 留到票据过期（至多 30 秒），结束的会话留墓碑到创建后 30.5 分钟。两张表各有每用户上限，
// 一个用户用满只拒他自己；全局上限只管内存（各约几 MB），要很多用户同时用满才会碰到。
const (
	directionSessionsMax     = 256
	directionSessionsPerUser = 16
	directionNoncesMax       = 1 << 16
	directionNoncesPerUser   = 512
	directionRetiredMax      = 1 << 16
	directionRetiredPerUser  = 512
)

type directionSessionKey struct {
	user int64
	id   [16]byte
}

type directionNonceKey struct {
	user  int64
	nonce [16]byte
}

// directionOwner 只拥有准入事实；后续字节流owner负责ACK与迁移，不重复维护授权表。
type directionOwner struct {
	mu       sync.Mutex
	scope    [16]byte
	sessions map[directionSessionKey]*directionPair
	nonces   map[directionNonceKey]int64
	perUser  map[int64]int
	retired  map[directionSessionKey]time.Time
	// 每用户计数：nonce 与墓碑各一份，随表的增删同步
	userNonces  map[int64]int
	userRetired map[int64]int
	closed      bool
}

type directionPair struct {
	key        directionSessionKey
	credential [32]byte
	up         net.Conn
	down       net.Conn
	generation uint64
	created    time.Time
	detached   time.Time
	logical    *directionStream
	upReady    bool
	downReady  bool
	downOffset uint64
}

func newDirectionOwner(scope [16]byte) (*directionOwner, error) {
	if scope == [16]byte{} {
		return nil, errDirectionTicket
	}
	return &directionOwner{scope: scope, sessions: make(map[directionSessionKey]*directionPair),
		nonces: make(map[directionNonceKey]int64), perUser: make(map[int64]int), retired: make(map[directionSessionKey]time.Time),
		userNonces: make(map[int64]int), userRetired: make(map[int64]int)}, nil
}

// admitChecked 的password来自调用方实时用户快照。密码撤销与该调用须由宿主用户发布锁串行化。
// 失败时连接仍归调用者；成功后连接归owner，替换的旧下行在锁外关闭。
func (o *directionOwner) admitChecked(wire []byte, password string, expected byte, conn net.Conn, now time.Time, prepare func(*directionPair) error) (*directionPair, error) {
	claims, err := verifyDirectionTicket(wire, password, o.scope, now)
	if err != nil || claims.Direction != expected || conn == nil {
		return nil, errDirectionTicket
	}
	o.mu.Lock()
	expired := o.pruneLocked(now)
	pair, old, err := o.admitLocked(claims, password, conn, now, prepare)
	o.mu.Unlock()
	for _, c := range expired {
		_ = c.Close()
	}
	if old != nil {
		_ = old.Close()
	}
	return pair, err
}

func (o *directionOwner) admitLocked(c DirectionClaims, password string, conn net.Conn, now time.Time, prepare func(*directionPair) error) (*directionPair, net.Conn, error) {
	nonce := directionNonceKey{c.UserID, c.Nonce}
	if o.closed || len(o.nonces) >= directionNoncesMax || o.userNonces[c.UserID] >= directionNoncesPerUser {
		return nil, nil, errDirectionTicket
	}
	if _, replay := o.nonces[nonce]; replay {
		return nil, nil, errDirectionTicket
	}
	key := directionSessionKey{c.UserID, c.SessionID}
	credential := sha256.Sum256([]byte(password))
	pair := o.sessions[key]
	if pair == nil {
		if _, ended := o.retired[key]; ended {
			return nil, nil, errDirectionTicket
		}
		if len(o.sessions)+len(o.retired) >= directionRetiredMax || o.perUser[c.UserID]+o.userRetired[c.UserID] >= directionRetiredPerUser {
			return nil, nil, errDirectionTicket
		}
		if c.Generation != 1 || len(o.sessions) >= directionSessionsMax || o.perUser[c.UserID] >= directionSessionsPerUser {
			return nil, nil, errDirectionTicket
		}
		pair = &directionPair{key: key, credential: credential, created: now, detached: now}
	} else if pair.credential != credential {
		return nil, nil, errDirectionTicket
	}
	if c.Direction == DirectionUp {
		if pair.up != nil {
			return nil, nil, errDirectionTicket
		}
	} else if pair.generation == math.MaxUint64 || c.Generation != pair.generation+1 {
		return nil, nil, errDirectionTicket
	}
	if prepare != nil {
		if err := prepare(pair); err != nil {
			return nil, nil, err
		}
	}
	if o.sessions[key] == nil {
		o.sessions[key] = pair
		o.perUser[c.UserID]++
	}
	o.nonces[nonce] = c.ExpiresAt
	o.userNonces[c.UserID]++
	var old net.Conn
	if c.Direction == DirectionUp {
		pair.up = conn
	} else {
		old, pair.down, pair.generation = pair.down, conn, c.Generation
		pair.downReady = false
	}
	if pair.up != nil && pair.down != nil {
		pair.detached = time.Time{}
	}
	return pair, old, nil
}

func (p *directionPair) expired(now time.Time) bool {
	return now.Sub(p.created) >= 30*time.Minute || (!p.detached.IsZero() && now.Sub(p.detached) >= 30*time.Second)
}

func (o *directionOwner) removeLocked(pair *directionPair) []net.Conn {
	if o.sessions[pair.key] != pair {
		return nil
	}
	delete(o.sessions, pair.key)
	// 预留墓碑容量在新会话准入时检查，不能为释放名额丢失结束记号。
	o.retired[pair.key] = pair.created.Add(30*time.Minute + 30*time.Second)
	o.userRetired[pair.key.user]++
	decrementUser(o.perUser, pair.key.user)
	var conns []net.Conn
	if pair.logical != nil {
		conns = append(conns, pair.logical)
	}
	if pair.up != nil {
		conns = append(conns, pair.up)
	}
	if pair.down != nil {
		conns = append(conns, pair.down)
	}
	return conns
}

// detach 校验连接身份，旧路径迟到的退出事件不能移除已经接上的新下行。
func (o *directionOwner) detach(pair *directionPair, direction byte, conn net.Conn, now time.Time) {
	o.mu.Lock()
	var conns []net.Conn
	if o.sessions[pair.key] == pair {
		if direction == DirectionUp && pair.up == conn {
			conns = o.removeLocked(pair)
		} else if direction == DirectionDown && pair.down == conn {
			pair.down = nil
			pair.detached = now
			conns = append(conns, conn)
		}
	}
	o.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// abandon 处理一条已准入却没能接上的路径（准入应答没写出去、收尾或 confirm 失败），并关掉它。
// 它仍是本会话该方向的当前路径时，客户端可能已当它接好了，结束整个会话、不留半配对，返回 true；
// 已被更新的代次替换时，客户端已经在新代次上续接，这时结束会话会杀掉正常续接的逻辑流，只关它自己，返回 false。
func (o *directionOwner) abandon(pair *directionPair, conn net.Conn) (current bool) {
	o.mu.Lock()
	var conns []net.Conn
	current = pair.up == conn || pair.down == conn
	if current {
		conns = o.removeLocked(pair)
	}
	o.mu.Unlock()
	_ = conn.Close()
	for _, c := range conns {
		_ = c.Close()
	}
	return current
}

func (o *directionOwner) end(pair *directionPair) {
	o.mu.Lock()
	conns := o.removeLocked(pair)
	o.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (o *directionOwner) revoke(user int64) {
	o.mu.Lock()
	var conns []net.Conn
	for _, pair := range o.sessions {
		if pair.key.user == user {
			conns = append(conns, o.removeLocked(pair)...)
		}
	}
	o.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// sweep由宿主定时调用；没有新请求时也必须回收未配对和失去下行的会话。
func (o *directionOwner) sweep(now time.Time) {
	o.mu.Lock()
	conns := o.pruneLocked(now)
	o.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// pruneLocked 删掉过期的 nonce、墓碑与会话，返回要在锁外关闭的连接。
func (o *directionOwner) pruneLocked(now time.Time) []net.Conn {
	var conns []net.Conn
	// 先结束过期会话：它们留下的墓碑若也已到期，本轮一起删掉
	for _, pair := range o.sessions {
		if pair.expired(now) {
			conns = append(conns, o.removeLocked(pair)...)
		}
	}
	for key, until := range o.nonces {
		if until <= now.Unix() {
			delete(o.nonces, key)
			decrementUser(o.userNonces, key.user)
		}
	}
	for key, until := range o.retired {
		if !now.Before(until) {
			delete(o.retired, key)
			decrementUser(o.userRetired, key.user)
		}
	}
	return conns
}

func decrementUser(counts map[int64]int, user int64) {
	if counts[user]--; counts[user] <= 0 {
		delete(counts, user)
	}
}

func (o *directionOwner) close() {
	o.mu.Lock()
	o.closed = true
	var conns []net.Conn
	for _, pair := range o.sessions {
		conns = append(conns, o.removeLocked(pair)...)
	}
	o.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}
