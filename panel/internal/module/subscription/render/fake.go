package render

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"strconv"
	"strings"
)

// 内鬼组的假订阅：把真线路克隆成「看着一样、连不上、不带任何真东西」的线路。
// 保留：名称、协议、端口、倍率、标签、链式组编号和一切非秘密的写法（传输方式、路径、加密方式……），客户端里看到的列表与真的一模一样。
// 换掉：服务器地址（IP 保留前两段、域名换成另一个域名，同后缀）、所有口令与密钥（同长度、同编码的假值）、
// 候选 IP 与监听地址、凡是写着真地址的字符串（SNI、Host 头等）、ECH 配置。
// 同一个种子（账号）对同一条真线路永远生成同一份假线路，用户多次拉取与多个客户端看到的一致，不会前后对不上。
// 只读 nodes（线路可能被进程内缓存共享）：返回新切片与深拷贝的 Config。

// fakeSecretKeys 是配置里要换成假值的键（小写）。写在订阅里会被客户端用到的口令、公钥、短 ID、证书指纹都在内。
var fakeSecretKeys = map[string]bool{
	"password": true, "passwd": true, "secret": true, "token": true, "psk": true, "auth": true,
	"obfs_password": true, "obfs-password": true, "mask_password": true,
	"public_key": true, "short_id": true, "short_ids": true,
	"cert_fingerprint": true, "cert_pin": true, "certificate_sha256": true,
	"scope": true, "uuid": true,
}

// fakeDropKeys 是只对服务端有意义、客户端写法里不会出现的敏感键：直接丢掉，不留在副本里。
var fakeDropKeys = map[string]bool{"private_key": true, "private-key": true, "dns_env": true}

// FakeNodes 按种子克隆出假线路。
func FakeNodes(seed string, nodes []Node) []Node {
	out := make([]Node, len(nodes))
	for i, n := range nodes {
		out[i] = fakeNode(seed, n)
	}
	return out
}

// FakeProxyUUID 给内鬼组账号造一个稳定的假用户标识，代替真的代理 UUID 写进订阅（真的一个字都不出去）。
func FakeProxyUUID(seed string) string {
	b := detBytes(16, seed, "proxy-uuid")
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func fakeNode(seed string, n Node) Node {
	c := n
	realHost := n.Host
	c.Host = fakeHost(seed, realHost)
	c.Config = nil
	if n.Config != nil {
		w := fakeWalker{seed: seed, realHost: realHost, fakeHost: c.Host}
		c.Config = w.object(n.Config)
	}
	if len(n.ECHConfigList) > 0 {
		c.ECHConfigList = detBytes(len(n.ECHConfigList), seed, "ech", realHost)
	}
	c.Tags = append([]string(nil), n.Tags...)
	return c
}

type fakeWalker struct {
	seed, realHost, fakeHost string
}

func (w fakeWalker) object(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		lk := strings.ToLower(k)
		if fakeDropKeys[lk] {
			continue
		}
		out[k] = w.value(lk, k, v)
	}
	return out
}

func (w fakeWalker) value(lk, key string, v any) any {
	switch x := v.(type) {
	case string:
		if fakeSecretKeys[lk] {
			return fakeLike(w.seed, key, x)
		}
		return w.text(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = w.value(lk, key, e)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, e := range x {
			if fakeSecretKeys[lk] {
				out[i] = fakeLike(w.seed, key, e)
			} else {
				out[i] = w.text(e)
			}
		}
		return out
	case map[string]any:
		return w.object(x)
	default:
		return v
	}
}

// text 处理普通字符串：整串是 IP 就换成同段假 IP；含真服务器地址的（SNI、Host 头、监听地址）换成假地址。
func (w fakeWalker) text(s string) string {
	if a, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil {
		return fakeIP(w.seed, a).String()
	}
	if w.realHost != "" {
		s = replaceFold(s, w.realHost, w.fakeHost)
	}
	return s
}

// replaceFold 不区分大小写地把 old 换成 repl。
func replaceFold(s, old, repl string) string {
	if old == "" {
		return s
	}
	ls, lo := strings.ToLower(s), strings.ToLower(old)
	var b strings.Builder
	for {
		i := strings.Index(ls, lo)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		b.WriteString(repl)
		s, ls = s[i+len(old):], ls[i+len(old):]
	}
}

// fakeHost 造假地址：IP 保留前两段（v6 保留前三组）其余随机；域名换掉主域名（同后缀）、保留子域名的写法，
// 不能留真主域名——随便一个子域名也许被通配解析到真服务器。
func fakeHost(seed, host string) string {
	if host == "" {
		return host
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return fakeIP(seed, a).String()
	}
	labels := strings.Split(strings.ToLower(host), ".")
	if len(labels) < 2 {
		return fakeWord(seed, host, 8)
	}
	tld := labels[len(labels)-1]
	// 两段式后缀（com.cn 之类）：倒数第二段很短时一并保留
	keep := 1
	if len(labels) >= 3 && len(labels[len(labels)-2]) <= 3 && len(tld) == 2 {
		keep = 2
	}
	sldIdx := len(labels) - keep - 1
	out := append([]string(nil), labels...)
	out[sldIdx] = fakeWord(seed, host, max(6, min(len(labels[sldIdx]), 12)))
	for i := 0; i < sldIdx; i++ {
		out[i] = fakeLabelLike(seed, host, i, labels[i])
	}
	return strings.Join(out, ".")
}

// fakeLabelLike 子域名换成同样写法（字母数字各位置同类）的假值，比如 hk01 → qm73。
func fakeLabelLike(seed, host string, idx int, label string) string {
	r := detBytes(len(label), seed, "label", host, string(rune('a'+idx))) //nolint:gosec // G115：idx 是域名标签序号（至多 127），只当派生假值的种子；换写法会改变已发出的假节点
	b := []byte(label)
	for i, ch := range b {
		switch {
		case ch >= '0' && ch <= '9':
			b[i] = byte('0' + int(r[i])%10)
		case ch >= 'a' && ch <= 'z':
			b[i] = byte('a' + int(r[i])%26)
		}
	}
	return string(b)
}

// fakeWord 造一个像样的主域名（辅音元音交替）。
func fakeWord(seed, host string, n int) string {
	const cons, vow = "bcdfghjklmnprstvwz", "aeiou"
	r := detBytes(n, seed, "word", host)
	b := make([]byte, n)
	for i := range b {
		if i%2 == 0 {
			b[i] = cons[int(r[i])%len(cons)]
		} else {
			b[i] = vow[int(r[i])%len(vow)]
		}
	}
	return string(b)
}

func fakeIP(seed string, a netip.Addr) netip.Addr {
	a = a.Unmap()
	r := detBytes(16, seed, "ip", a.String())
	if a.Is4() {
		b := a.As4()
		b[2], b[3] = r[0], r[1]
		if b[3] == 0 || b[3] == 255 {
			b[3] = 17 + r[2]%200
		}
		out := netip.AddrFrom4(b)
		if out == a {
			b[3] ^= 0x5a
			out = netip.AddrFrom4(b)
		}
		return out
	}
	b := a.As16()
	copy(b[6:], r[:10])
	out := netip.AddrFrom16(b)
	if out == a {
		b[15] ^= 0x5a
		out = netip.AddrFrom16(b)
	}
	return out
}

// fakeLike 造与原值同长度、同编码的假密钥：能按 base64 往返的按同样的字节数重新编码（保证强校验的客户端也认得格式），
// 纯十六进制的保持大小写，其余按字母数字。
func fakeLike(seed, key, orig string) string {
	if orig == "" {
		return orig
	}
	// REALITY 公钥的字段语义固定要求 32 字节、无填充 Base64URL；不能从原串猜字母表。
	// 只含字母数字的原公钥同时符合 RawStdEncoding 与 RawURLEncoding，按前者重编码假字节会生成客户端拒绝的 + 或 /。
	lk := strings.ToLower(key)
	if lk == "public_key" {
		if raw, err := base64.RawURLEncoding.DecodeString(orig); err == nil && len(raw) == 32 {
			return base64.RawURLEncoding.EncodeToString(detBytes(len(raw), seed, "secret", key, orig))
		}
	}
	// 证书指纹字段固定是十六进制；64 位十六进制原值也可能被 Base64 解码器接受，不能按探测顺序误判。
	if (lk == "short_id" || lk == "short_ids" || lk == "cert_fingerprint" || lk == "cert_pin" || lk == "certificate_sha256") && isHex(orig) && len(orig)%2 == 0 {
		h := hex.EncodeToString(detBytes(len(orig)/2, seed, "secret", key, orig))
		if orig == strings.ToUpper(orig) && orig != strings.ToLower(orig) {
			return strings.ToUpper(h)
		}
		return h
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		if raw, err := enc.DecodeString(orig); err == nil && len(raw) >= 8 && enc.EncodeToString(raw) == orig {
			return enc.EncodeToString(detBytes(len(raw), seed, "secret", key, orig))
		}
	}
	if isHex(orig) && len(orig)%2 == 0 {
		h := hex.EncodeToString(detBytes(len(orig)/2, seed, "secret", key, orig))
		if orig == strings.ToUpper(orig) && orig != strings.ToLower(orig) {
			return strings.ToUpper(h)
		}
		return h
	}
	const alnum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	r := detBytes(len(orig), seed, "secret", key, orig)
	b := make([]byte, len(orig))
	for i := range b {
		b[i] = alnum[int(r[i])%len(alnum)]
	}
	return string(b)
}

func isHex(s string) bool {
	for _, c := range s {
		digit, lower, upper := c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F'
		if !digit && !lower && !upper {
			return false
		}
	}
	return true
}

// detBytes 是由种子与若干部件决定的 n 个伪随机字节（SHA-256 计数器流）：同输入同输出，不同账号互不相同。
func detBytes(n int, parts ...string) []byte {
	h := sha256.New()
	for _, p := range parts {
		// 长度前缀防止「ab」+「c」与「a」+「bc」撞成同一输入
		h.Write([]byte(strconv.Itoa(len(p)) + ":"))
		h.Write([]byte(p))
	}
	base := h.Sum(nil)
	out := make([]byte, 0, n+sha256.Size)
	for ctr := uint32(0); len(out) < n; ctr++ {
		var c [4]byte
		binary.BigEndian.PutUint32(c[:], ctr)
		sum := sha256.Sum256(append(append([]byte(nil), base...), c[:]...))
		out = append(out, sum[:]...)
	}
	return out[:n]
}
