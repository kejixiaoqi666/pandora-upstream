package hysteria2

import (
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
)

// HY3 的 obfs2 混淆接到服务端（Pandora 改动，上游没有；线格式见 hy3wire/obfs2.go）。

// ObfsTypeObfs2 是节点配置 obfs.type 的取值。
const ObfsTypeObfs2 = "obfs2"

// packetObfs 是批量混淆层（salamander_batch_linux.go）用的包级混淆（Salamander、
// obfs2）。open 原地解开并把 QUIC 包挪到开头，返回长度，负数表示丢弃；seal 把 src
// 封进 dst，rnd 是调用方一次取好的 randSize() 字节随机数，padOK 为假时不补长
// （GSO 分段要等长）。seal 会被多条连接的发送循环并发调用，open 只在唯一的收包
// goroutine 里调。
type packetObfs interface {
	segmentOverhead() int
	maxOverhead() int
	randSize() int
	open(p []byte) int
	seal(dst, src, rnd []byte, padOK bool) int
}

type obfs2Obfs struct {
	codec  *hy3wire.Obfs2
	replay *hy3wire.ReplayGuard
	// now 给测试换时钟；生产是 time.Now。
	now func() time.Time
}

func newObfs2Obfs(password string) (*obfs2Obfs, error) {
	codec, err := hy3wire.NewObfs2(password)
	if err != nil {
		return nil, err
	}
	return &obfs2Obfs{codec: codec, replay: hy3wire.NewReplayGuard(0), now: time.Now}, nil
}

func (*obfs2Obfs) segmentOverhead() int { return hy3wire.Obfs2Overhead }
func (*obfs2Obfs) maxOverhead() int     { return hy3wire.Obfs2Overhead + hy3wire.Obfs2MaxPad }

// randSize：nonce 加 1 字节补长随机数。
func (*obfs2Obfs) randSize() int { return hy3wire.Obfs2NonceSize + 1 }

func (o *obfs2Obfs) open(p []byte) int {
	n, ts, nonce, ok := o.codec.Open(p)
	if !ok {
		return -1
	}
	// 只有握手包查时间窗与重放：重放 Initial 会让服务端回包，等于确认有服务；
	// 1-RTT 短包头的重放由 QUIC 自己的包号去重挡住。
	if hy3wire.IsLongHeader(p[:n]) && !o.replay.Accept(nonce, ts, o.now()) {
		return -1
	}
	return n
}

func (o *obfs2Obfs) seal(dst, src, rnd []byte, padOK bool) int {
	pad := 0
	if padOK {
		pad = hy3wire.PadFor(len(src), rnd[hy3wire.Obfs2NonceSize])
	}
	return o.codec.Seal(dst, rnd[:hy3wire.Obfs2NonceSize], src, pad, o.now())
}
