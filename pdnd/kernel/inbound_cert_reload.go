package kernel

import (
	"crypto/tls"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"
)

// 手填证书文件（cert_mode=file）改了自动生效（升级计划批 4）。
//
// 以前 file 证书在入站启动时加载一次，管理员在机器上换了证书文件（certbot 续期、手动替换），
// 要等面板改一次配置、入站重建才用上，证书过期前容易忘。现在握手取证书时每 certReloadEvery
// 最多查一次两个文件的修改时间与大小，变了就重新加载：新握手用新证书，已建立的连接不受影响，入站不重建。
// 加载失败（只换了一半、私钥不配对）保留旧证书继续服务，同一版文件只记一次告警，文件再变时再试。

// certReloadEvery 是两次查文件之间的最短间隔（测试里调小）。
var certReloadEvery = 60 * time.Second

// fileStamp 是一个文件的修改时间与大小；任一变了就当换过。
type fileStamp struct {
	mod  int64
	size int64
}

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
	// seen 是上一次查到的两个文件状态（只在抢到 CAS 的 goroutine 里读写）。
	seenCert, seenKey fileStamp
	// busy 保证同一时刻只有一个 goroutine 在查文件（间隔调得很小时也不并发改 seen）。
	busy atomic.Bool
	log  *slog.Logger
}

// loadFileCert 现在就加载密钥对，读不出来返回错误（入站不起，同以前）。
func loadFileCert(certPath, keyPath string) (*fileCert, error) {
	c := &fileCert{certPath: certPath, keyPath: keyPath, log: slog.Default()}
	// 先记文件状态再加载：加载期间文件被换，下一次查时状态对不上会再加载一次，不会漏。
	c.seenCert, _ = stampOf(certPath)
	c.seenKey, _ = stampOf(keyPath)
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, fmt.Errorf("TLS certificate: %w", err)
	}
	c.cur.Store(&cert)
	c.next.Store(time.Now().Add(certReloadEvery).UnixNano())
	return c, nil
}

// get 是给 tls.Config.GetCertificate 的取证书函数。
func (c *fileCert) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	now := time.Now().UnixNano()
	if next := c.next.Load(); now >= next && c.next.CompareAndSwap(next, now+int64(certReloadEvery)) {
		if c.busy.CompareAndSwap(false, true) {
			c.reload()
			c.busy.Store(false)
		}
	}
	return c.cur.Load(), nil
}

// reload 在文件状态变了时重新加载；失败保留旧证书。
func (c *fileCert) reload() {
	certStamp, errCert := stampOf(c.certPath)
	keyStamp, errKey := stampOf(c.keyPath)
	if errCert != nil || errKey != nil {
		// 文件暂时不在（正在替换）：不动，下一轮再看。只在第一次发现时记一条。
		if certStamp != c.seenCert || keyStamp != c.seenKey {
			c.log.Warn("入站证书文件读不到，继续用旧证书", "cert_err", errCert, "key_err", errKey)
		}
		c.seenCert, c.seenKey = certStamp, keyStamp
		return
	}
	if certStamp == c.seenCert && keyStamp == c.seenKey {
		return
	}
	c.seenCert, c.seenKey = certStamp, keyStamp
	cert, err := tls.LoadX509KeyPair(c.certPath, c.keyPath)
	if err != nil {
		c.log.Warn("入站证书文件已变但加载失败，继续用旧证书", "err", err)
		return
	}
	c.cur.Store(&cert)
	c.log.Info("入站证书文件已变，新握手改用新证书")
}
