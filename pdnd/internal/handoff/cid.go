package handoff

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"net"
	"sync/atomic"
)

// 每代每监听组一把随机密钥。加密完整的「零前缀 + 唯一序号」，轮换的
// CID 也可独立识别，不从来包学习、不保留连接表。只判归属，验包仍靠 QUIC。
type cidOwner struct {
	block cipher.Block
	next  atomic.Uint64
}

type generator[T any] struct {
	*cidOwner
	convert func([]byte) T
}

// QUICIDs 在启动 QUIC 监听前调用。三个 quic-go 版本的 CID 类型不同。
func QUICIDs[T any](conn net.PacketConn, convert func([]byte) T) interface {
	ConnectionIDLen() int
	GenerateConnectionID() (T, error)
} {
	if group, ok := conn.(interface{ QUICPrimary() net.PacketConn }); ok {
		conn = group.QUICPrimary()
	}
	p, ok := conn.(interface{ setOwner(*cidOwner) })
	if !ok {
		return nil
	}
	var key [16]byte
	rand.Read(key[:])
	block, _ := aes.NewCipher(key[:])
	o := &cidOwner{block: block}
	p.setOwner(o)
	return generator[T]{o, convert}
}

func (generator[T]) ConnectionIDLen() int { return aes.BlockSize }

func (g generator[T]) GenerateConnectionID() (T, error) {
	var id [aes.BlockSize]byte
	binary.BigEndian.PutUint64(id[8:], g.next.Add(1))
	g.block.Encrypt(id[:], id[:])
	return g.convert(id[:]), nil
}

func (o *cidOwner) owns(b []byte) bool {
	if len(b) < 1+aes.BlockSize {
		return false
	}
	// 短头 DCID 紧跟首字节；长头还带版本和显式长度。
	off := 1
	if b[0]&0x80 != 0 {
		if b[5] != aes.BlockSize || len(b) < 6+aes.BlockSize {
			return false
		}
		off = 6
	}
	var plain [aes.BlockSize]byte
	o.block.Decrypt(plain[:], b[off:])
	n := binary.BigEndian.Uint64(plain[8:])
	return subtle.ConstantTimeCompare(plain[:8], make([]byte, 8)) == 1 && n != 0 && n <= o.next.Load()
}
