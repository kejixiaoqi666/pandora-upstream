// 下单来源设置：客户端 UA 规则。建单时订单模块按这张表认出「这张单是哪个客户端下的」，
// 记进订单的下单来源（orders.source = client，明细是规则名称）。只影响记录，不影响下单本身；每次建单现查库，改了下一单即生效。
package service

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	keyOrderSourceClientUARules = "order_source.client_ua_rules" // []ClientUARule，缺省空，最多 ClientUARuleMax 条

	auditOrderSourceChanged = "settings.order_source_updated"

	// ClientUARuleMax 是客户端 UA 规则的条数上限。
	ClientUARuleMax = 50
	// ClientUANameMax 是规则名称的字数上限（与 orders.source_detail 的 64 字上限相容）。
	ClientUANameMax = 32
	// ClientUAKeywordMin、ClientUAKeywordMax 是 UA 关键字的字数范围；太短的关键字会把普通浏览器也认成客户端。
	ClientUAKeywordMin = 2
	ClientUAKeywordMax = 64
)

var orderSourceKeys = []string{keyOrderSourceClientUARules}

// ClientUARule 是一条客户端 UA 规则：下单请求的 UA 含 Keyword（不分大小写）时，来源记为客户端 Name。
type ClientUARule struct {
	Name    string `json:"name"`
	Keyword string `json:"keyword"`
}

// OrderSource 是下单来源设置组。
type OrderSource struct {
	// ClientUARules 按先后匹配，第一条命中的为准
	ClientUARules []ClientUARule
}

// OrderSource 读取下单来源设置。库里的值解不开时 Warn 后按空表：读的人是建单，不能因为这项记录用的设置坏了让下单失败。
func (s *Service) OrderSource(ctx context.Context) (OrderSource, error) {
	vals, err := s.store.Values(ctx, orderSourceKeys)
	if err != nil {
		return OrderSource{}, err
	}
	return decodeOrderSource(ctx, vals), nil
}

// NormalizeOrderSource 去掉名称与关键字的首尾空白；不改先后。
func NormalizeOrderSource(v OrderSource) OrderSource {
	out := OrderSource{ClientUARules: make([]ClientUARule, 0, len(v.ClientUARules))}
	for _, r := range v.ClientUARules {
		out.ClientUARules = append(out.ClientUARules, ClientUARule{
			Name:    strings.TrimSpace(r.Name),
			Keyword: strings.TrimSpace(r.Keyword),
		})
	}
	return out
}

// ValidateOrderSource 校验规则：条数、名称与关键字的长度、控制字符、关键字不重复（不分大小写）。fields 键是请求的 JSON 路径。
func ValidateOrderSource(v OrderSource) error {
	fields := map[string]string{}
	if len(v.ClientUARules) > ClientUARuleMax {
		fields["client_ua_rules"] = "客户端 UA 规则最多 50 条"
	}
	seen := map[string]bool{}
	for i, r := range v.ClientUARules {
		p := "client_ua_rules." + strconv.Itoa(i)
		switch n := utf8.RuneCountInString(r.Name); {
		case n == 0:
			fields[p+".name"] = "名称必填"
		case n > ClientUANameMax:
			fields[p+".name"] = "名称最多 32 个字"
		case hasControl(r.Name):
			fields[p+".name"] = "名称里不能有控制字符"
		}
		switch n := utf8.RuneCountInString(r.Keyword); {
		case n < ClientUAKeywordMin:
			fields[p+".keyword"] = "UA 关键字至少 2 个字"
		case n > ClientUAKeywordMax:
			fields[p+".keyword"] = "UA 关键字最多 64 个字"
		case hasControl(r.Keyword):
			fields[p+".keyword"] = "UA 关键字里不能有控制字符"
		default:
			k := strings.ToLower(r.Keyword)
			if seen[k] {
				fields[p+".keyword"] = "UA 关键字重复了"
			}
			seen[k] = true
		}
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return nil
}

// SetOrderSource 在锁住本组各行的事务里整份写入；有改动才写 settings.order_source_updated 审计。
func (s *Service) SetOrderSource(ctx context.Context, v OrderSource) error {
	v = NormalizeOrderSource(v)
	if err := ValidateOrderSource(v); err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		vals, err := s.store.LockValues(ctx, orderSourceKeys)
		if err != nil {
			return err
		}
		old := decodeOrderSource(ctx, vals)
		changes, b, a := diff(orderSourceMap(old), orderSourceMap(v))
		if len(changes) == 0 {
			return nil
		}
		if err := s.writeChanges(ctx, changes); err != nil {
			return err
		}
		return s.writeAudit(ctx, auditOrderSourceChanged, auditResourceSettings, map[string]any{
			"group":  "order_source",
			"before": b,
			"after":  a,
		})
	})
}

// MatchClientUA 按先后找第一条关键字出现在 ua 里的规则（不分大小写），返回名称；没有命中回空串。
func (v OrderSource) MatchClientUA(ua string) string {
	if ua == "" {
		return ""
	}
	low := strings.ToLower(ua)
	for _, r := range v.ClientUARules {
		if r.Keyword != "" && strings.Contains(low, strings.ToLower(r.Keyword)) {
			return r.Name
		}
	}
	return ""
}

func decodeOrderSource(ctx context.Context, vals map[string]json.RawMessage) OrderSource {
	rules := decodePurchaseItem(ctx, vals, keyOrderSourceClientUARules, []ClientUARule{}, func(rs []ClientUARule) bool {
		return ValidateOrderSource(OrderSource{ClientUARules: rs}) == nil
	})
	if rules == nil {
		rules = []ClientUARule{}
	}
	return OrderSource{ClientUARules: rules}
}

func orderSourceMap(v OrderSource) map[string]any {
	rules := v.ClientUARules
	if rules == nil {
		rules = []ClientUARule{}
	}
	// diff 用 reflect.DeepEqual 比较；切片原样放进去，审计里看到的就是整张表
	return map[string]any{keyOrderSourceClientUARules: rules}
}
