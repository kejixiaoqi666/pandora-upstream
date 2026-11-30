package hy3wire

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 端口池（能力名 portpool）：认证响应里下发这个用户自己的一组跳跃端口与换端口间隔，
// 客户端在这几个端口之间轮换。
//
// 每个用户拿到的是节点跳跃端口的一个子集（按用户口令与节点密钥的 HMAC 挑，同一节点
// 进程里同一用户每次都一样）：订阅里不用写端口，一个用户的端口被封不等于全部端口
// 暴露；管理员改跳跃端口，用户下次连接就拿到新的。
const (
	HeaderPortPool = "Hysteria-PortPool"
	// PortPoolSize 是每个用户分到的端口数上限。
	PortPoolSize = 8
)

// PickPorts 从 ports 里为 key 挑至多 k 个端口：HMAC-SHA256(secret, key) 当随机源做
// Fisher-Yates，结果按升序。ports 不改动。
func PickPorts(secret []byte, key string, ports []uint16, k int) []uint16 {
	pool := slices.Clone(ports)
	k = min(k, len(pool))
	mac := hmac.New(sha256.New, secret)
	var stream []byte
	block := uint32(0)
	next := func() uint32 {
		if len(stream) < 4 {
			mac.Reset()
			mac.Write([]byte(key))
			mac.Write(binary.BigEndian.AppendUint32(nil, block))
			block++
			stream = mac.Sum(nil)
		}
		v := binary.BigEndian.Uint32(stream)
		stream = stream[4:]
		return v
	}
	for i := 0; i < k; i++ {
		j := i + int(next()%uint32(len(pool)-i))
		pool[i], pool[j] = pool[j], pool[i]
	}
	out := pool[:k]
	slices.Sort(out)
	return out
}

// FormatPortPool 写成 "ports=20001,20007;interval=30"（间隔按秒）。
func FormatPortPool(ports []uint16, interval time.Duration) string {
	var b strings.Builder
	b.WriteString("ports=")
	for i, p := range ports {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(int(p)))
	}
	b.WriteString(";interval=")
	b.WriteString(strconv.Itoa(int(interval / time.Second)))
	return b.String()
}

// ErrPortPool 表示端口池头格式不对。
var ErrPortPool = errors.New("hy3: malformed port pool")

// ParsePortPool 读 FormatPortPool 的输出。
func ParsePortPool(value string) ([]uint16, time.Duration, error) {
	var ports []uint16
	var interval time.Duration
	for _, part := range strings.Split(value, ";") {
		key, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return nil, 0, ErrPortPool
		}
		switch key {
		case "ports":
			for _, s := range strings.Split(val, ",") {
				n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 16)
				if err != nil || n == 0 {
					return nil, 0, ErrPortPool
				}
				ports = append(ports, uint16(n))
			}
		case "interval":
			n, err := strconv.Atoi(val)
			if err != nil || n <= 0 {
				return nil, 0, ErrPortPool
			}
			interval = time.Duration(n) * time.Second
		}
	}
	if len(ports) == 0 || interval == 0 {
		return nil, 0, ErrPortPool
	}
	return ports, interval, nil
}
