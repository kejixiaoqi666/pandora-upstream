package frawwire

import (
	"container/list"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// 认证之前的信令请求不在节点上留状态，也不占认证之后的名额：
//
//   - 挑战是无状态的：32 字节 = 到期时间（8）‖ 随机数（8）‖ HMAC-SHA256(本入站随机密钥, 前 16 字节) 的前 16 字节。
//     发挑战不进任何表，谁来要都给，挑战表不会被灌满。
//   - 防重放只记用过的挑战，而且只在用户的证明核对通过之后记（usedChallenges），按用户设上限：
//     认证不过的请求一条状态都不留；一个用户用满只拒他自己。
//   - 认证之前的请求（读请求体、WebSocket 交换）按来源占名额（signalSlots），满了拒；认证通过后归还，
//     建会话等重活另占 inflight（认证之后才拿）。
const (
	signalChallengeTTL = 30 * time.Second
	// 用过的挑战留到到期（30 秒）：每用户至多 1024 个，全部至多 1<<16 个（只管内存）。
	maxUsedChallengesPerUser = 1024
	maxUsedChallenges        = 1 << 16
	// 认证之前同时在处理的请求：全部 1024 个，同一来源（IPv4 地址、IPv6 /64）8 个；占满全部至少要 128 个来源。
	// 实测每个（TLS 连接加 net/http 的读写缓冲与协程）约 42KB，占满约 43MB；每个至多占 signalPreauthReadTimeout。
	maxSignalPreauth          = 1024
	maxSignalPreauthPerSource = 8
)

// signalPreauthReadTimeout 是拿到认证前名额之后读完请求体（WebSocket：读完问候与报价）的限时。
// 没有它时一个请求能占名额的时长由服务器的 ReadTimeout（20 秒）或 WebSocket 的 15 秒决定，
// 慢慢发请求体就能把名额一直占着。变量只为测试能改短。
var signalPreauthReadTimeout = 5 * time.Second

type usedChallenge struct {
	token   string
	user    string
	expires time.Time
}

type signalAdmission struct {
	key [32]byte

	mu       sync.Mutex
	used     map[string]*list.Element // token → *usedChallenge
	order    list.List                // 按记入先后，过期的从前面删
	userUsed map[string]int

	slots signalSlots
}

func newSignalAdmission() *signalAdmission {
	a := &signalAdmission{used: make(map[string]*list.Element), userUsed: make(map[string]int)}
	_, _ = rand.Read(a.key[:]) // crypto/rand.Read 不会返回错误
	a.slots.bySource = make(map[string]int)
	return a
}

func (a *signalAdmission) challengeMAC(head []byte) []byte {
	mac := hmac.New(sha256.New, a.key[:])
	_, _ = mac.Write([]byte("pandora/fraw/challenge/v1\x00"))
	_, _ = mac.Write(head)
	return mac.Sum(nil)[:16]
}

func (a *signalAdmission) issue(now time.Time) string {
	var token [32]byte
	binary.BigEndian.PutUint64(token[:8], uint64(now.Add(signalChallengeTTL).Unix()))
	_, _ = rand.Read(token[8:16])
	copy(token[16:], a.challengeMAC(token[:16]))
	return base64.RawURLEncoding.EncodeToString(token[:])
}

// check 核对挑战是本入站发的、没过期，返回到期时间。不记任何状态。
func (a *signalAdmission) check(token string, now time.Time) (time.Time, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != 32 || !hmac.Equal(raw[16:], a.challengeMAC(raw[:16])) {
		return time.Time{}, false
	}
	expires := time.Unix(int64(binary.BigEndian.Uint64(raw[:8])), 0)
	if !now.Before(expires) || expires.Sub(now) > signalChallengeTTL+time.Second {
		return time.Time{}, false
	}
	return expires, true
}

// consume 在用户证明核对通过之后记下用过的挑战；已用过、已到期或该用户份额满了返回 false。
// now 是调用方先取的时刻，只用来清过期项；到期与否在锁里按当前时刻再判一次：调用方取 now 之后、
// 拿到锁之前，别的请求可能已按更晚的时刻把这条挑战的记录当过期项清掉，只看 now 会让它再被用一次。
func (a *signalAdmission) consume(token, user string, expires, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !time.Now().Before(expires) {
		return false
	}
	for front := a.order.Front(); front != nil; front = a.order.Front() {
		entry := front.Value.(*usedChallenge)
		if now.Before(entry.expires) {
			break
		}
		a.order.Remove(front)
		delete(a.used, entry.token)
		if a.userUsed[entry.user]--; a.userUsed[entry.user] <= 0 {
			delete(a.userUsed, entry.user)
		}
	}
	if _, replay := a.used[token]; replay || len(a.used) >= maxUsedChallenges || a.userUsed[user] >= maxUsedChallengesPerUser {
		return false
	}
	a.used[token] = a.order.PushBack(&usedChallenge{token: token, user: user, expires: expires})
	a.userUsed[user]++
	return true
}

// admitPreauth 给 HTTP 信令请求占认证前名额，并把之后的读压到 signalPreauthReadTimeout。
// 返回的 done 归还名额并撤掉这个读限时（可重复调用）：认证之后不再读请求体，撤掉免得
// HTTP/1 的后台读到点出错、取消请求上下文（建会话还要用它）。
func (a *signalAdmission) admitPreauth(w http.ResponseWriter, r *http.Request) (done func(), ok bool) {
	release, ok := a.slots.acquire(r.RemoteAddr)
	if !ok {
		return nil, false
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(signalPreauthReadTimeout))
	return func() {
		release()
		_ = controller.SetReadDeadline(time.Time{})
	}, true
}

// signalSlots 是认证之前的请求名额。HTTP 请求没法像连接那样踢掉最老的，满了就拒。
type signalSlots struct {
	mu       sync.Mutex
	total    int
	bySource map[string]int
}

// acquire 按 remote（http.Request.RemoteAddr，socket 观察到的来源）占一个名额；release 可重复调用。
func (s *signalSlots) acquire(remote string) (release func(), ok bool) {
	source := ""
	if endpoint, err := netip.ParseAddrPort(remote); err == nil {
		source = core.DeviceKey(endpoint.Addr().String())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.total >= maxSignalPreauth || s.bySource[source] >= maxSignalPreauthPerSource {
		return nil, false
	}
	s.total++
	s.bySource[source]++
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.total--
			if s.bySource[source]--; s.bySource[source] <= 0 {
				delete(s.bySource, source)
			}
		})
	}, true
}
