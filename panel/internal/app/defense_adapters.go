package app

import (
	"context"
	"net/netip"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
)

// defenseLogins 把审计的按 IP 聚合读适配成节点防御画像要的登录佐证：只交出每个 IP 上的不同账号个数，不交账号 id。
type defenseLogins struct{ a *auditsvc.Service }

var _ securitysvc.LoginCorroboration = defenseLogins{}

// AccountsByIP 按审计里用户身份的事件统计 since 以来每个 IP 上的不同账号数（管理员自己的操作不算，审计层已排除）。
func (d defenseLogins) AccountsByIP(ctx context.Context, ips []string, since time.Time) (map[string]int, error) {
	set, err := d.a.TraceIPs(ctx, auditsvc.TraceIPQuery{Since: since, ExtraIPs: ips})
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(set.Rows))
	for _, row := range set.Rows {
		a, err := netip.ParseAddr(row.IP)
		if err != nil || row.Accounts <= 0 {
			continue
		}
		out[a.Unmap().WithZone("").String()] = row.Accounts
	}
	return out, nil
}
