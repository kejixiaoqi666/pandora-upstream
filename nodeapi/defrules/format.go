// Package defrules 是防御规则包（docs/node-defense/DESIGN.md I3/I4/I6、特性 DEF-401～403）的线格式、签名与节点侧匹配表。
// 面板编码并签名，节点严格解码、验签、过断路器后原子换表。规则是数据不是代码：只认已知的操作与级别，
// 条数、字节数、前缀宽度与 TTL 都有上限，任何一处不合规就整包拒绝（旧表原样保留）。
//
// 线格式（大端，v1）：
//
//	头（36 字节）  "PDRB" | 版本 u8=1 | 种类 u8（1 快照 / 2 增量）| 保留 u16=0 | seq u64 | base_seq u64 | 签发时间 u64 | 条数 u32
//	每条规则       操作 u8 | 级别 u8 | 地址族 u8（4/6）| 前缀长度 u8 | ttl 秒 u32 | 规则 id u64 | 原因 u16 | 地址 4 或 16 字节（主机位必须为 0）
//	尾（32 字节）  前面所有字节的 SHA-256
//
// 签名不在包里：面板用 Ed25519 对「域前缀 + 整个包」签名，经 DefenseRules.signature 单独带（sign.go）。
package defrules

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"time"
)

// 上限。改动要同步测试与 docs/node-defense/DESIGN.md。
const (
	Version      = 1
	MaxBundle    = 4 << 20 // 整包字节数
	MaxRules     = 100_000 // 单个包的规则条数
	MinTTL       = time.Minute
	MaxTTL       = 30 * 24 * time.Hour // 节点上每条规则最长 30 天（I6）；面板侧的永久 L5 靠定期重签续满
	MinPrefix4   = 8
	MinPrefix6   = 16
	headerSize   = 36
	trailerSize  = sha256.Size
	recordFixed  = 18
	magic        = "PDRB"
	LevelTemp    = 4 // L4 临时丢弃
	LevelLong    = 5 // L5 长期封禁
	maxReasonVal = 1<<16 - 1

	// 灰名单（外部情报，DEF-602）只能把来源放在 L2 降级或 L3 拖延，永远不会丢弃连接；TTL 比丢弃规则短得多，
	// 面板每次编译都会重新断言，断了联系的节点一天之内就自己放行。
	LevelDegrade = 2
	LevelTarpit  = 3
	MaxGreyTTL   = 24 * time.Hour
)

// Kind 是包的种类。
type Kind uint8

const (
	// Snapshot 是完整规则集：节点用它整个替换该面板的规则。
	Snapshot Kind = 1
	// Delta 在 BaseSeq 对应的规则集上加删；节点手里不是 BaseSeq 就拒收，等面板发快照。
	Delta Kind = 2
)

// Op 是规则的操作。
type Op uint8

const (
	// Deny 加一条丢弃规则（同 id 已有则覆盖）。
	Deny Op = 1
	// Remove 删掉 id 对应的规则，只在增量里出现；不存在也不算错。
	Remove Op = 2
	// Grey 加一条灰名单规则：命中的来源在节点上被抬到 L2 或 L3（只限制未认证连接），不丢弃。
	// 旧版节点不认识这个操作，会整包拒收；所以面板只在灰名单策略开启后才发它（先升级节点，再开策略）。
	Grey Op = 3
)

// Rule 是一条规则。Remove 只用 ID。
type Rule struct {
	Op     Op
	Level  uint8
	Prefix netip.Prefix
	// TTL 相对节点收到包的时刻起算（用本机单调时钟，不依赖两端时钟一致）。
	TTL time.Duration
	ID  uint64
	// Reason 的低 15 位是面板定义的原因编号（节点只原样记日志）；最高位 ReasonObserve 表示只观察。
	Reason uint16
}

// ReasonObserve 置位的规则只观察：命中时节点按 monitor 处理（只记「本来会丢」），不管该级的开关是不是 enforce。
// 策略预置（如国内机房）在 monitor 阶段用它，让同一级别里别的、已经 enforce 的规则不受牵连。
const ReasonObserve uint16 = 1 << 15

// Bundle 是一个规则包。
type Bundle struct {
	Kind    Kind
	Seq     uint64
	BaseSeq uint64
	Issued  time.Time
	Rules   []Rule
}

// 解码错误。调用方只需要知道「整包拒绝」，细节给日志。
var (
	ErrTooLarge  = errors.New("defrules: 规则包超过大小上限")
	ErrMalformed = errors.New("defrules: 规则包格式不对")
	ErrChecksum  = errors.New("defrules: 规则包校验和不符")
)

func malformed(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrMalformed, fmt.Sprintf(format, a...))
}

// validate 检查一条规则；Encode 与 Decode 共用，所以编出来的包一定能被解开，解开的规则一定合规。
func (r Rule) validate(kind Kind) error {
	if r.ID == 0 {
		return errors.New("规则 id 不能为 0")
	}
	switch r.Op {
	case Deny:
		if r.Level != LevelTemp && r.Level != LevelLong {
			return fmt.Errorf("丢弃规则的级别只能是 L4 或 L5，得 %d", r.Level)
		}
		if r.TTL < MinTTL || r.TTL > MaxTTL {
			return fmt.Errorf("ttl 必须在 %v 到 %v 之间，得 %v", MinTTL, MaxTTL, r.TTL)
		}
		if r.TTL%time.Second != 0 {
			return errors.New("ttl 只精确到秒")
		}
	case Grey:
		if r.Level != LevelDegrade && r.Level != LevelTarpit {
			return fmt.Errorf("灰名单规则的级别只能是 L2 或 L3，得 %d", r.Level)
		}
		if r.TTL < MinTTL || r.TTL > MaxGreyTTL {
			return fmt.Errorf("灰名单 ttl 必须在 %v 到 %v 之间，得 %v", MinTTL, MaxGreyTTL, r.TTL)
		}
		if r.TTL%time.Second != 0 {
			return errors.New("ttl 只精确到秒")
		}
	case Remove:
		if kind != Delta {
			return errors.New("删除操作只能出现在增量包里")
		}
		if r.Level != 0 || r.TTL != 0 || r.Reason != 0 {
			return errors.New("删除操作不带级别、ttl、原因")
		}
		return nil // 删除只认 id，前缀不参与
	default:
		return fmt.Errorf("未知的操作 %d", r.Op)
	}
	p := r.Prefix
	if !p.IsValid() {
		return errors.New("前缀无效")
	}
	a := p.Addr()
	if a.Is4In6() || a.Zone() != "" {
		return errors.New("前缀必须是纯 IPv4 或 IPv6，不能是 v4 映射写法或带 zone")
	}
	if p.Masked() != p {
		return errors.New("前缀的主机位必须为 0")
	}
	if a.Is4() && p.Bits() < MinPrefix4 || a.Is6() && p.Bits() < MinPrefix6 {
		return fmt.Errorf("前缀太宽：%v", p)
	}
	return nil
}

// Encode 校验并编码。规则条数超限、种类与 seq 不合规都返回错误。
func Encode(b Bundle) ([]byte, error) {
	if err := b.validate(); err != nil {
		return nil, err
	}
	size := headerSize + trailerSize
	for _, r := range b.Rules {
		size += recordFixed + addrLen(r)
	}
	if size > MaxBundle {
		return nil, ErrTooLarge
	}
	out := make([]byte, 0, size)
	out = append(out, magic...)
	out = append(out, Version, byte(b.Kind), 0, 0)
	out = binary.BigEndian.AppendUint64(out, b.Seq)
	out = binary.BigEndian.AppendUint64(out, b.BaseSeq)
	out = binary.BigEndian.AppendUint64(out, uint64(b.Issued.Unix()))
	out = binary.BigEndian.AppendUint32(out, uint32(len(b.Rules)))
	for _, r := range b.Rules {
		fam := byte(4)
		if r.Prefix.Addr().Is6() {
			fam = 6
		}
		bits := byte(0)
		var addr []byte
		if r.Op != Remove {
			bits = byte(r.Prefix.Bits())
			addr = r.Prefix.Addr().AsSlice()
		} else {
			// 删除不带前缀，用 IPv4 的全零占位，让记录长度固定、解码简单
			addr = make([]byte, 4)
		}
		out = append(out, byte(r.Op), r.Level, fam, bits)
		out = binary.BigEndian.AppendUint32(out, uint32(r.TTL/time.Second))
		out = binary.BigEndian.AppendUint64(out, r.ID)
		out = binary.BigEndian.AppendUint16(out, r.Reason)
		out = append(out, addr...)
	}
	sum := sha256.Sum256(out)
	return append(out, sum[:]...), nil
}

func addrLen(r Rule) int {
	if r.Op != Remove && r.Prefix.Addr().Is6() {
		return 16
	}
	return 4
}

func (b Bundle) validate() error {
	if len(b.Rules) > MaxRules {
		return ErrTooLarge
	}
	if b.Seq == 0 {
		return errors.New("seq 必须大于 0")
	}
	switch b.Kind {
	case Snapshot:
		if b.BaseSeq != 0 {
			return errors.New("快照的 base_seq 必须为 0")
		}
	case Delta:
		if b.BaseSeq == 0 || b.BaseSeq >= b.Seq {
			return errors.New("增量的 base_seq 必须大于 0 且小于 seq")
		}
	default:
		return fmt.Errorf("未知的包种类 %d", b.Kind)
	}
	seen := make(map[uint64]struct{}, len(b.Rules))
	for i, r := range b.Rules {
		if err := r.validate(b.Kind); err != nil {
			return fmt.Errorf("第 %d 条规则：%w", i, err)
		}
		if _, dup := seen[r.ID]; dup {
			return fmt.Errorf("第 %d 条规则：id %d 重复", i, r.ID)
		}
		seen[r.ID] = struct{}{}
	}
	return nil
}

// Decode 严格解码：先看大小与校验和，再逐字段验证，多余字节、保留位非零、重复 id、不合规规则都整包拒绝。
func Decode(data []byte) (Bundle, error) {
	if len(data) > MaxBundle {
		return Bundle{}, ErrTooLarge
	}
	if len(data) < headerSize+trailerSize {
		return Bundle{}, malformed("长度 %d 小于最小值", len(data))
	}
	body, trailer := data[:len(data)-trailerSize], data[len(data)-trailerSize:]
	if sum := sha256.Sum256(body); !bytes.Equal(sum[:], trailer) {
		return Bundle{}, ErrChecksum
	}
	if string(body[:4]) != magic {
		return Bundle{}, malformed("魔数不对")
	}
	if body[4] != Version {
		return Bundle{}, malformed("不认识的版本 %d", body[4])
	}
	if body[6] != 0 || body[7] != 0 {
		return Bundle{}, malformed("保留位非零")
	}
	b := Bundle{
		Kind:    Kind(body[5]),
		Seq:     binary.BigEndian.Uint64(body[8:16]),
		BaseSeq: binary.BigEndian.Uint64(body[16:24]),
		Issued:  time.Unix(int64(binary.BigEndian.Uint64(body[24:32])), 0).UTC(),
	}
	n := binary.BigEndian.Uint32(body[32:36])
	if n > MaxRules {
		return Bundle{}, ErrTooLarge
	}
	// 先按最小记录长度校验总长，再分配，免得声明百万条的小包撑内存
	if uint64(n)*uint64(recordFixed+4) > uint64(len(body)-headerSize) {
		return Bundle{}, malformed("声明了 %d 条规则但字节不够", n)
	}
	b.Rules = make([]Rule, 0, n)
	rest := body[headerSize:]
	for i := uint32(0); i < n; i++ {
		if len(rest) < recordFixed+4 {
			return Bundle{}, malformed("第 %d 条规则被截断", i)
		}
		r := Rule{
			Op: Op(rest[0]), Level: rest[1],
			TTL:    time.Duration(binary.BigEndian.Uint32(rest[4:8])) * time.Second,
			ID:     binary.BigEndian.Uint64(rest[8:16]),
			Reason: binary.BigEndian.Uint16(rest[16:18]),
		}
		fam, bits := rest[2], int(rest[3])
		alen := 4
		switch fam {
		case 4:
		case 6:
			alen = 16
		default:
			return Bundle{}, malformed("第 %d 条规则：地址族 %d", i, fam)
		}
		if len(rest) < recordFixed+alen {
			return Bundle{}, malformed("第 %d 条规则被截断", i)
		}
		raw := rest[recordFixed : recordFixed+alen]
		rest = rest[recordFixed+alen:]
		if r.Op == Remove {
			if fam != 4 || bits != 0 || !allZero(raw) {
				return Bundle{}, malformed("第 %d 条规则：删除操作的前缀字段必须是占位零", i)
			}
		} else {
			addr, _ := netip.AddrFromSlice(raw)
			if bits > addr.BitLen() {
				return Bundle{}, malformed("第 %d 条规则：前缀长度 %d", i, bits)
			}
			r.Prefix = netip.PrefixFrom(addr, bits)
		}
		b.Rules = append(b.Rules, r)
	}
	if len(rest) != 0 {
		return Bundle{}, malformed("尾部多出 %d 字节", len(rest))
	}
	if err := b.validate(); err != nil {
		return Bundle{}, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	return b, nil
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}
