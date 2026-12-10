package kernel

// 数据面按需嗅探时的分流判定（DialTCP / ListenUDP 用）：要不要嗅探、拨号这一刻按哪份 meta 选出站、嗅探补了哪个域名。

import (
	"context"

	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
)

// sniffs 报告这条连接要不要先嗅探再选出站。嗅出的域名、协议只能多拦、不能少拦（#117 审查阻塞 1）：SNI、Host 由客户端
// 自己填，「按域名放行」排在「按 IP / 端口拦截」前面时，伪造一个放行的域名就能连上本来被拦的目标。所以按嗅探前的信息
// 已经判成 block 的直接拦，不嗅探；只有没被拦的才嗅探，嗅探后判成 block 照样拦。NeedsSniff 在前：不用嗅探的连接不多查一次。
func (p *routedDataPlane) sniffs(r *Runtime, meta route.Meta) bool {
	return r.NeedsSniff(meta) && r.Select(meta) != BlockTag
}

// dialMeta 返回拨号这一刻按哪份 meta 选出站。嗅探开始时只在当时的 runtime 上判过原始目标，嗅探期间分流可能热换
// 成新规则：原始目标在新规则下已经是 block 的照拦（按原始 meta 选，选出的就是 block），只能多拦、不能少拦，同 sniffs；
// 否则按嗅探补全后的选。
//
// 这里按原始 meta 判要带按需解析（Runtime.route），sniffs 那次不带：域名目标要解析了才比得上 IP 类规则，不带的话
// 「app_protocol → 直连」排在「IP 段 → 拦截」前面时，解析到段内的域名嗅出协议就放行了。sniffs 在入站的调用方里，
// 不为它等 DNS；这里已在嗅探包装自己的 goroutine 里。解析结果放进交回的 ctx，按嗅探后的 meta 再分流时复用，不问第二次。
func dialMeta(ctx context.Context, cur *Runtime, orig, sniffed route.Meta) (route.Meta, context.Context) {
	tag, _, routed := cur.route(ctx, orig)
	if tag == BlockTag {
		return orig, outbound.WithRouted(ctx, routed)
	}
	// 交回的只当解析结果复用（All）：嗅探后的分流若又按 IP 类规则判，会用它自己的 Use 覆盖；命中不看 IP 的规则时
	// 直连按全部地址连，不沿用嗅探前那条 IP 类规则收窄的 Use。
	return sniffed, outbound.WithRouted(ctx, routed.Unrestricted())
}

// sniffedDomain 返回嗅探补进 meta 的域名（客户端给了域名时不补，返回空）。
func sniffedDomain(orig, sniffed route.Meta) string {
	if orig.Domain == "" {
		return sniffed.Domain
	}
	return ""
}
