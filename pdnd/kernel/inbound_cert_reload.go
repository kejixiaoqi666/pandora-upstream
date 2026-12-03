package kernel

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"
)

// 手填证书文件（cert_mode=file）改了自动生效。
//
// 以前 file 证书在入站启动时加载一次，管理员在机器上换了证书文件（certbot 续期、手动替换），
// 要等面板改一次配置、入站重建才用上，证书过期前容易忘。现在握手取证书时每 certReloadEvery
// 最多查一次两个文件的修改时间与大小，和当前证书加载时的不一样就重新加载：新握手用新证书，已建立的连接不受影响，入站不重建。
// 加载失败（只换了一半、私钥不配对、暂时读不了：权限还没改好、fd 用尽）保留旧证书继续服务，下一个间隔再试，
// 直到加载成功；所以权限修好（chmod 只改 ctime）之后也会换上。新的一对已过期、而当前证书还有效时同样保留旧证书，
// 当前的也过期了才换上。同一版文件的同一种问题只记一次告警。
//
// 这些判断只在同一个入站的生命周期里有效：面板推配置重建入站、回滚恢复旧入站、pdnd 重启时，入站直接装上文件里那一对，哪怕已过期。
// 心跳报的到期时间来自 NotAfter（NativeCore.InboundCertNotAfter），和握手用的是同一张：没有连接的空闲入站也按间隔查文件，
// 两边不会分叉。

// certReloadEvery 是两次查文件之间的最短间隔（测试里调小）；certNow 是它用的时钟（测试里拨快）。
var (
	certReloadEvery = 60 * time.Second
	certNow         = time.Now
)

// fileStamp 是一个文件的修改时间与大小；任一变了就当换过。
type fileStamp struct {
	mod  int64
	size int64
}

// pairStamp 是证书、私钥两个文件的状态。
type pairStamp struct{ cert, key fileStamp }

func stampOf(path string) (fileStamp, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{mod: fi.ModTime().UnixNano(), size: fi.Size()}, nil
}

// fileCert 持有当前生效的文件证书，按需重新加载。并发安全：握手 goroutine 同时调 get。
type fileCert struct {
	certPath, keyPath string
	cur               atomic.Pointer[tls.Certificate]
	// next 是下一次允许查文件的时刻（UnixNano）；抢到 CAS 的那个握手去查，其余直接用当前证书。
	next atomic.Int64
	// 下面三个只在持有 busy 的 goroutine 里读写。
	// loaded 是当前证书加载前查到的两个文件状态：只在换上新证书时更新，没换上（加载失败、新的已过期）就留着旧的，下一次再试。
	loaded pairStamp
	// warned、warnedMsg 是最近一次告警的文件状态与内容：同一版文件的同一种问题只记一次。
	warned    pairStamp
	warnedMsg string
	// busy 保证同一时刻只有一个 goroutine 在查文件（间隔调得很小时也不并发改上面的状态）。
	busy atomic.Bool
	log  *slog.Logger
}

// loadFileCert 现在就加载密钥对，读不出来返回错误（入站不起，同以前）。
func loadFileCert(certPath, keyPath string) (*fileCert, error) {
	c := &fileCert{certPath: certPath, keyPath: keyPath, log: slog.Default()}
	// 先记文件状态再加载：加载期间文件被换，下一次查时状态对不上会再加载一次，不会漏。
	c.loaded.cert, _ = stampOf(certPath)
	c.loaded.key, _ = stampOf(keyPath)
	cert, err := loadKeyPair(certPath, keyPath)
	if err != nil {
		return nil, fmt.Errorf("TLS certificate: %w", err)
	}
	c.cur.Store(&cert)
	c.next.Store(certNow().Add(certReloadEvery).UnixNano())
	return c, nil
}

// loadKeyPair 加载密钥对并保证 Leaf 有值（GODEBUG=x509keypairleaf=0 时标准库不填）。
func loadKeyPair(certPath, keyPath string) (tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil || cert.Leaf != nil {
		return cert, err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, err
	}
	cert.Leaf = leaf
	return cert, nil
}

// current 返回此刻在服务的证书；到了检查间隔先查一次文件（握手与 NotAfter 共用）。
func (c *fileCert) current() *tls.Certificate {
	at := certNow()
	now := at.UnixNano()
	if next := c.next.Load(); now >= next && c.next.CompareAndSwap(next, now+int64(certReloadEvery)) {
		if c.busy.CompareAndSwap(false, true) {
			c.reload(at)
			c.busy.Store(false)
		}
	}
	return c.cur.Load()
}

// get 是给 tls.Config.GetCertificate 的取证书函数。
func (c *fileCert) get(*tls.ClientHelloInfo) (*tls.Certificate, error) { return c.current(), nil }

// NotAfter 是此刻在服务的那张的到期时间（实现 base.CertExpiry，心跳读它）。
func (c *fileCert) NotAfter() time.Time { return c.current().Leaf.NotAfter }

// reload 在文件状态和当前证书加载时的不一样时重新加载；换不上就保留旧证书，下一次再试。
func (c *fileCert) reload(now time.Time) {
	var st pairStamp
	var errCert, errKey error
	st.cert, errCert = stampOf(c.certPath)
	st.key, errKey = stampOf(c.keyPath)
	if errCert != nil || errKey != nil {
		// 文件暂时不在（正在替换）：不动，下一轮再看。
		c.warnOnce(st, "入站证书文件读不到，继续用旧证书", "cert_err", errCert, "key_err", errKey)
		return
	}
	if st == c.loaded {
		return
	}
	cert, err := loadKeyPair(c.certPath, c.keyPath)
	if err != nil {
		c.warnOnce(st, "入站证书文件已变但加载失败，继续用旧证书，下一轮再试", "err", err)
		return
	}
	if old := c.cur.Load(); !now.Before(cert.Leaf.NotAfter) && old != nil && now.Before(old.Leaf.NotAfter) {
		c.warnOnce(st, "入站证书文件换成了已过期的证书，继续用还有效的旧证书", "not_after", cert.Leaf.NotAfter)
		return
	}
	c.cur.Store(&cert)
	c.loaded = st
	c.log.Info("入站证书文件已变，新握手改用新证书", "cert_path", c.certPath, "not_after", cert.Leaf.NotAfter)
}

// warnOnce 记一条带证书路径的告警；同一版文件的同一种问题只记一次。
func (c *fileCert) warnOnce(st pairStamp, msg string, args ...any) {
	if st == c.warned && msg == c.warnedMsg {
		return
	}
	c.warned, c.warnedMsg = st, msg
	c.log.Warn(msg, append([]any{"cert_path", c.certPath}, args...)...)
}
