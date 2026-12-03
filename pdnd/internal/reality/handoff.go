package reality

// This file is Pandora's handoff-only server boundary. The upstream REALITY
// Server function is a target-site mirror and intentionally waits for the
// mirror session to finish. NativeCore needs a different lifecycle: after the
// authenticated TLS 1.3 flight and client Finished are complete, it must own
// the live encrypted connection immediately. The wire cryptography remains
// the vendored REALITY implementation; routing and protocol ownership stay
// outside this package.
//
// 与上游 XTLS/REALITY 的差异（Pandora 改动）：
//   - 上游 Server 在认证不过时自己把连接与 dest 双向拷贝到结束；这里改为
//     返回 *RejectedError，把已经收到全部已读字节的 dest 连接交还调用方，由
//     调用方（kernel/reality_listener.go）带上下行字节与时长上限去拷贝。
//     对探测方而言结果与上游一致：完整拿到 dest 的握手与响应。
//   - 认证通过之后 dest 的握手飞行不合法、客户端 Finished 不对等情况仍直接
//     关闭（上游同样不回落这类已认证连接）。
//   - dest 的握手飞行：单条记录上限从上游的 8192 放宽到 TLS 记录上限
//     （www.microsoft.com 的证书记录 8273 字节，上游同样用不了它）；EncryptedExtensions
//     到 Finished 并成一条记录（cloudflare、dl.google.com）时立即合成握手，与上游
//     tls.go 一致——原先这里还在等后面几条记录，握手挂到 15 秒截止。
//   - 加了 (*Conn).TakeBufferedForDirect，供 XTLS Vision 直通取走读方向已缓冲的
//     字节（上游没有这个方法，Xray 是用反射直接读 input / rawInput 两个字段）。
//   - 握手完成后放掉 hand / rawInput 被握手撑大的底层数组（releaseHandshakeBuffers）。
//   - conn.go 的 writeRecordLocked：一次 Write 切出的多条记录合并成一次底层写
//     （writeCoalesceLimit），线上字节不变。
//   - conn.go 的 Read：调用方经 SetReadCoalescing 打开后，把 rawInput 里已整条到齐的
//     后续记录一并解出（readBufferedRecords，绝不等网络）；默认关闭，Vision 只在
//     读侧不会再切直通之后打开。

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/mlkem"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/pires/go-proxyproto"
	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/hkdf"
)

// RejectedError 表示连接在认证判定之前被拒（不是 TLS 1.3、SNI 不在白名单、
// ClientHello 读不出、REALITY 认证不过）。此时客户端已发出的每个字节都已经
// 经 MirrorConn 原样写给了 Target，调用方应把原始连接与 Target 双向拷贝
// （上游 REALITY 的回落行为），用完负责关闭两者。
type RejectedError struct {
	Target net.Conn
	Reason error
	// Detail 是拒绝的子原因，给防御层上报用（节点侧按它细分 reality_reject）。
	Detail RejectDetail
}

func (e *RejectedError) Error() string { return e.Reason.Error() }
func (e *RejectedError) Unwrap() error { return e.Reason }

// RejectDetail 是 REALITY 认证前拒绝的子原因编号。写进上报线格式（DefenseBucket.detail），只增不改。
type RejectDetail uint8

const (
	RejectUnknown    RejectDetail = iota
	RejectNotTLS                  // 读不出 ClientHello：非 TLS、截断、超时
	RejectVersion                 // 协商出的版本不是 TLS 1.3
	RejectSNI                     // SNI 不在 server_names 里
	RejectNoKeyShare              // ClientHello 没有 X25519 密钥份额
	RejectAuth                    // 会话 ID 解不开：公钥不对，或根本是普通浏览器
	RejectTimeSkew                // 客户端时间与本机偏差超过 max_time_diff
	RejectShortID                 // shortId 不在名单
	RejectClientVer               // 客户端版本越界
)

// rejectDetailOf 把 authenticateHandoff 的错误映射成子原因。
func rejectDetailOf(err error) RejectDetail {
	var d *detailError
	if errors.As(err, &d) {
		return d.detail
	}
	return RejectAuth
}

// detailError 给认证阶段的错误挂上子原因，错误文本不变。
type detailError struct {
	detail RejectDetail
	err    error
}

func (e *detailError) Error() string { return e.err.Error() }
func (e *detailError) Unwrap() error { return e.err }

func withDetail(d RejectDetail, err error) error { return &detailError{detail: d, err: err} }

// ServerHandoff performs the REALITY server handshake and returns as soon as
// a client is authenticated. Clients rejected before authentication get a
// *RejectedError carrying the dest connection so the caller can fall back to
// it; failures after authentication close both connections.
func ServerHandoff(ctx context.Context, conn net.Conn, config *Config) (*Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if conn == nil || config == nil || config.DialContext == nil {
		return nil, fmt.Errorf("REALITY: invalid handoff arguments")
	}
	target, err := config.DialContext(ctx, config.Type, config.Dest)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("REALITY: failed to dial dest: %w", err)
	}
	if config.Xver == 1 || config.Xver == 2 {
		if _, err := proxyproto.HeaderProxyFromAddrs(config.Xver, conn.RemoteAddr(), conn.LocalAddr()).WriteTo(target); err != nil {
			_ = target.Close()
			_ = conn.Close()
			return nil, fmt.Errorf("REALITY: failed to send PROXY protocol: %w", err)
		}
	} else if config.Xver != 0 {
		_ = target.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("REALITY: unsupported PROXY protocol version %d", config.Xver)
	}

	mutex := new(sync.Mutex)
	handoff := &MirrorConn{Mutex: mutex, Conn: conn, Target: target}
	hs := serverHandshakeStateTLS13{
		c:   &Conn{conn: handoff, config: config},
		ctx: ctx,
	}

	mutex.Lock()
	hs.clientHello, _, err = hs.c.readClientHello(ctx)
	if err != nil {
		mutex.Unlock()
		return nil, &RejectedError{Target: target, Reason: fmt.Errorf("REALITY: failed to read client hello: %w", err), Detail: RejectNotTLS}
	}
	if hs.c.vers != VersionTLS13 || hs.clientHello == nil {
		mutex.Unlock()
		return nil, &RejectedError{Target: target, Reason: fmt.Errorf("REALITY: client hello rejected"), Detail: RejectVersion}
	}
	if !config.ServerNames[hs.clientHello.serverName] {
		mutex.Unlock()
		return nil, &RejectedError{Target: target, Reason: fmt.Errorf("REALITY: client hello rejected"), Detail: RejectSNI}
	}
	if err := authenticateHandoff(&hs, config); err != nil {
		mutex.Unlock()
		return nil, &RejectedError{Target: target, Reason: err, Detail: rejectDetailOf(err)}
	}
	// From this point all TLS records must go directly to the client. The
	// mirror wrapper is only needed to forward the initial ClientHello.
	hs.c.conn = conn
	mutex.Unlock()

	if err := readTargetFlight(&hs, target, config); err != nil {
		_ = target.Close()
		_ = conn.Close()
		return nil, err
	}
	if err := hs.readClientFinished(); err != nil {
		_ = target.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("REALITY: client Finished rejected: %w", err)
	}
	hs.c.isHandshakeComplete.Store(true)
	_ = target.Close()
	hs.c.releaseHandshakeBuffers()
	return hs.c, nil
}

// authenticateHandoff mirrors only the authentication portion of the
// upstream server path. The caller holds the MirrorConn mutex.
func authenticateHandoff(hs *serverHandshakeStateTLS13, config *Config) error {
	var peerPub []byte
	for _, keyShare := range hs.clientHello.keyShares {
		if keyShare.group == X25519 && len(keyShare.data) == 32 {
			peerPub = keyShare.data
			break
		}
	}
	if peerPub == nil {
		for _, keyShare := range hs.clientHello.keyShares {
			if keyShare.group == X25519MLKEM768 && len(keyShare.data) == mlkem.EncapsulationKeySize768+32 {
				peerPub = keyShare.data[mlkem.EncapsulationKeySize768:]
				break
			}
		}
	}
	if peerPub == nil {
		return withDetail(RejectNoKeyShare, fmt.Errorf("REALITY: client has no supported X25519 key share"))
	}
	var err error
	if hs.c.AuthKey, err = curve25519.X25519(config.PrivateKey, peerPub); err != nil {
		return fmt.Errorf("REALITY: derive auth key: %w", err)
	}
	if _, err = hkdf.New(sha256.New, hs.c.AuthKey, hs.clientHello.random[:20], []byte("REALITY")).Read(hs.c.AuthKey); err != nil {
		return fmt.Errorf("REALITY: derive handshake key: %w", err)
	}
	block, err := aes.NewCipher(hs.c.AuthKey)
	if err != nil {
		return fmt.Errorf("REALITY: auth cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("REALITY: auth AEAD: %w", err)
	}
	ciphertext := make([]byte, 32)
	plainText := make([]byte, 32)
	copy(ciphertext, hs.clientHello.sessionId)
	// Xray computes the AEAD AAD over the ClientHello with the plaintext
	// 32-byte session envelope in place, then replaces that field with the
	// ciphertext. Reconstruct that AAD explicitly instead of relying on slice
	// aliasing between sessionId and original (which is not guaranteed by the
	// parser and breaks QUIC's bare-handshake path).
	aad := append([]byte(nil), hs.clientHello.original...)
	if len(aad) >= 39+32 && len(hs.clientHello.sessionId) == 32 {
		copy(aad[39:39+32], plainText)
	}
	if _, err = aead.Open(plainText[:0], hs.clientHello.random[20:], ciphertext, aad); err != nil {
		return fmt.Errorf("REALITY: client authentication failed: %w", err)
	}
	copy(hs.clientHello.sessionId, ciphertext)
	copy(hs.c.ClientVer[:], plainText)
	hs.c.ClientTime = time.Unix(int64(binary.BigEndian.Uint32(plainText[4:])), 0)
	copy(hs.c.ClientShortId[:], plainText[8:])
	if config.MinClientVer != nil && Value(hs.c.ClientVer[:]...) < Value(config.MinClientVer...) {
		return withDetail(RejectClientVer, fmt.Errorf("REALITY: client version below minimum"))
	}
	if config.MaxClientVer != nil && Value(hs.c.ClientVer[:]...) > Value(config.MaxClientVer...) {
		return withDetail(RejectClientVer, fmt.Errorf("REALITY: client version above maximum"))
	}
	if config.MaxTimeDiff != 0 && time.Since(hs.c.ClientTime).Abs() > config.MaxTimeDiff {
		return withDetail(RejectTimeSkew, fmt.Errorf("REALITY: client time skew exceeds limit"))
	}
	if !config.ShortIdAccepted(hs.c.ClientShortId) {
		return withDetail(RejectShortID, fmt.Errorf("REALITY: client shortId rejected"))
	}
	// handoff 不走 processClientHello，那里才填 serverName；认证通过后在这里补上，
	// ConnectionState().ServerName 才有值（节点日志按它记握手 SNI，TCP 与 QUIC 两条路共用）。
	hs.c.serverName = hs.clientHello.serverName
	return nil
}

// targetRecordMax 是 dest 单条握手记录允许的最大长度：TLS 1.3 记录上限（头 + 2^14 +
// 256），合成时按它补齐填充，见 tls.go 的 empty。targetFlightMax 是整段服务端
// 飞行（ServerHello、CCS、加密握手记录、可选的票据）缓冲的上限。
const (
	targetRecordMax = recordHeaderLen + maxCiphertextTLS13
	targetFlightMax = 64 << 10
)

func readTargetFlight(hs *serverHandshakeStateTLS13, target net.Conn, config *Config) error {
	s2cSaved := make([]byte, 0, targetRecordMax)
	buf := make([]byte, targetRecordMax)
	handshakeLen := 0
	for {
		n, err := target.Read(buf)
		if n == 0 {
			if err != nil {
				return fmt.Errorf("REALITY: target handshake read: %w", err)
			}
			continue
		}
		s2cSaved = append(s2cSaved, buf[:n]...)
		if len(s2cSaved) > targetFlightMax {
			return fmt.Errorf("REALITY: target handshake too large")
		}
		complete := true
		// coalesced：dest 把 EncryptedExtensions 到 Finished 并成了一条记录，后面不会
		// 再有单独的 Certificate / CertificateVerify / Finished 记录可等。
		coalesced := false
		// The target's NewSessionTicket is optional. Capture its record length
		// when it is already in the buffered flight so the native handshake can
		// mirror it, but never wait forever for a post-handshake ticket.
		for i := range types {
			if hs.c.out.handshakeLen[i] != 0 {
				continue
			}
			if i == 6 && len(s2cSaved) == 0 {
				break
			}
			complete = false
			if handshakeLen == 0 {
				if len(s2cSaved) <= recordHeaderLen {
					break
				}
				if Value(s2cSaved[1:3]...) != VersionTLS12 ||
					(i == 0 && (recordType(s2cSaved[0]) != recordTypeHandshake || s2cSaved[5] != typeServerHello)) ||
					(i == 1 && (recordType(s2cSaved[0]) != recordTypeChangeCipherSpec || s2cSaved[5] != 1)) ||
					(i > 1 && recordType(s2cSaved[0]) != recordTypeApplicationData) {
					return fmt.Errorf("REALITY: target returned an invalid TLS flight")
				}
				handshakeLen = recordHeaderLen + Value(s2cSaved[3:5]...)
			}
			if handshakeLen > targetRecordMax || (i == 1 && handshakeLen != 6) {
				return fmt.Errorf("REALITY: target TLS record length invalid")
			}
			if i == 2 && handshakeLen > 512 {
				hs.c.out.handshakeLen[i] = handshakeLen
				// Do not alias the scratch read buffer: subsequent target reads
				// reuse buf and would corrupt the synthesized QUIC handshake flight.
				hs.c.out.handshakeBuf = make([]byte, 0, size)
				coalesced = true
				break
			}
			if handshakeLen == 0 || len(s2cSaved) < handshakeLen {
				break
			}
			if i == 0 {
				hs.hello = new(serverHelloMsg)
				if !hs.hello.unmarshal(s2cSaved[recordHeaderLen:handshakeLen]) ||
					hs.hello.vers != VersionTLS12 || hs.hello.supportedVersion != VersionTLS13 ||
					cipherSuiteTLS13ByID(hs.hello.cipherSuite) == nil ||
					(!((hs.hello.serverShare.group == X25519 && len(hs.hello.serverShare.data) == 32) ||
						(hs.hello.serverShare.group == X25519MLKEM768 && len(hs.hello.serverShare.data) == mlkem.CiphertextSize768+32))) {
					return fmt.Errorf("REALITY: target ServerHello invalid")
				}
			}
			hs.c.out.handshakeLen[i] = handshakeLen
			s2cSaved = s2cSaved[handshakeLen:]
			handshakeLen = 0
		}
		// REALITY 握手失败时，客户端只看得到连接被断，服务端这头连一行
		// 日志都没有。这条按需打开的诊断给出唯一能定位问题的一组数字：
		// 七段握手记录各自的长度（0 表示还没识别到）、缓冲区剩余、
		// 以及是否判定为完整。默认零开销。
		if os.Getenv("REALITY_TRACE") != "" {
			fmt.Fprintf(os.Stderr, "[REALITY] read=%d saved=%d lens=%v complete=%v\n", n, len(s2cSaved), hs.c.out.handshakeLen, complete)
		}
		if complete || coalesced || hs.c.out.handshakeLen[5] != 0 {
			if err := hs.handshake(); err != nil {
				return fmt.Errorf("REALITY: synthesize server handshake: %w", err)
			}
			return nil
		}
	}
}

// realityTraceEnabled / realityTracef 是按需打开的握手诊断。
// REALITY 握手失败时两头都拿不到可用信息，这是唯一的抓手。
var realityTraceEnabled = os.Getenv("REALITY_TRACE") != ""

func realityTracef(format string, args ...any) {
	if !realityTraceEnabled {
		return
	}
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// TakeBufferedForDirect 交出读方向已缓冲、尚未交给上层的字节，供 XTLS Vision 切到
// 直通（command=2）后改读底层连接（Pandora 改动）。
//
// plain 是已解密、还没被 Read 取走的明文（input）；raw 是已从底层连接读入、还没
// 解密的原始字节（rawInput）——对端切到直通之后发来的裸流量可能已经被读进这里，
// 丢掉就是数据缺口。两者都清空后返回。调用之后不得再经本连接读。
func (c *Conn) TakeBufferedForDirect() (plain, raw []byte) {
	c.in.Lock()
	defer c.in.Unlock()
	if n := c.input.Len(); n > 0 {
		plain = make([]byte, n)
		_, _ = c.input.Read(plain)
	}
	if c.rawInput.Len() > 0 {
		raw = append([]byte(nil), c.rawInput.Bytes()...)
		c.rawInput.Reset()
	}
	return plain, raw
}
