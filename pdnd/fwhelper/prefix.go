package fwhelper

import (
	"net/netip"
	"sort"
	"time"
)

// nft 的区间集合里元素不能互相重叠，而节点给的前缀可能嵌套（手工 /24 里有自动 /32）。
// 下面两个函数在助手里把它们规整成互不相交的集合，且不改变「哪个地址封多久」的语义。

// ancestorOf 在 kept 里找包含 p（含相等）的那一个前缀；kept 内部互不相交，所以至多一个。
func ancestorOf[V any](kept map[netip.Prefix]V, p netip.Prefix) (netip.Prefix, bool) {
	for b := p.Bits(); b >= 0; b-- {
		q := netip.PrefixFrom(p.Addr(), b).Masked()
		if _, ok := kept[q]; ok {
			return q, true
		}
	}
	return netip.Prefix{}, false
}

func byWidthThenAddr(a, b netip.Prefix) bool {
	if a.Bits() != b.Bits() {
		return a.Bits() < b.Bits()
	}
	return a.Addr().Less(b.Addr())
}

func byAddrThenWidth(a, b netip.Prefix) bool {
	if a.Addr() != b.Addr() {
		return a.Addr().Less(b.Addr())
	}
	return a.Bits() < b.Bits()
}

// mergePrefixes 去重并丢掉被别的前缀包含的前缀（并集语义），结果按地址排序。
func mergePrefixes(in []netip.Prefix) []netip.Prefix {
	sorted := append([]netip.Prefix(nil), in...)
	sort.Slice(sorted, func(i, j int) bool { return byWidthThenAddr(sorted[i], sorted[j]) })
	kept := map[netip.Prefix]struct{}{}
	for _, p := range sorted {
		if _, ok := ancestorOf(kept, p); ok {
			continue
		}
		kept[p] = struct{}{}
	}
	out := make([]netip.Prefix, 0, len(kept))
	for p := range kept {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return byAddrThenWidth(out[i], out[j]) })
	return out
}

// disjointDeny 把可能嵌套的丢弃前缀规整成互不相交的元素：每个地址的有效期取覆盖它的所有前缀里最长的。
// 按宽度从宽到窄处理，所以后到的前缀只会落在已有前缀里面（或与之不相交）：被包含且有效期不更长的丢掉；
// 有效期更长的，把外层前缀拆成「外层减去它」的若干段（保持外层的有效期）再放它自己。
func disjointDeny(in []DenyElem) ([]DenyElem, error) {
	sorted := append([]DenyElem(nil), in...)
	sort.Slice(sorted, func(i, j int) bool { return byWidthThenAddr(sorted[i].Prefix, sorted[j].Prefix) })
	kept := map[netip.Prefix]time.Duration{}
	for _, e := range sorted {
		q, ok := ancestorOf(kept, e.Prefix)
		switch {
		case !ok:
			kept[e.Prefix] = e.TTL
		case kept[q] >= e.TTL:
			// 已被覆盖，且覆盖者封得不比它短
		default:
			// 相同前缀也走这里：subtractPrefix(q, q) 什么都不剩，等于把有效期换成更长的
			old := kept[q]
			delete(kept, q)
			for _, piece := range subtractPrefix(q, e.Prefix) {
				kept[piece] = old
			}
			kept[e.Prefix] = e.TTL
		}
		if len(kept) > maxDenyElements {
			return nil, bad("规整后的 deny 元素超过 %d（嵌套前缀拆出的段太多）", maxDenyElements)
		}
	}
	out := make([]DenyElem, 0, len(kept))
	for p, ttl := range kept {
		out = append(out, DenyElem{Prefix: p, TTL: ttl})
	}
	sort.Slice(out, func(i, j int) bool { return byAddrThenWidth(out[i].Prefix, out[j].Prefix) })
	return out, nil
}

// subtractPrefix 返回 outer 去掉 inner 之后剩下的前缀（inner 必须在 outer 里面且更窄）：
// 沿着 inner 的路径从 outer 往下走，每一层留下另一半。
func subtractPrefix(outer, inner netip.Prefix) []netip.Prefix {
	var out []netip.Prefix
	for b := outer.Bits() + 1; b <= inner.Bits(); b++ {
		on := netip.PrefixFrom(inner.Addr(), b).Masked()
		out = append(out, netip.PrefixFrom(flipBit(on.Addr(), b-1), b))
	}
	return out
}

// flipBit 翻转地址里第 bit 位（从最高位起数，0 起）。
func flipBit(a netip.Addr, bit int) netip.Addr {
	if a.Is4() {
		b := a.As4()
		b[bit/8] ^= 0x80 >> (bit % 8)
		return netip.AddrFrom4(b)
	}
	b := a.As16()
	b[bit/8] ^= 0x80 >> (bit % 8)
	return netip.AddrFrom16(b)
}
