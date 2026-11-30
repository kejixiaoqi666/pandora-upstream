package streamframe

import (
	"errors"

	M "github.com/sagernet/sing/common/metadata"
)

// UDPAssociationDestination把无初始目标的多目标关联规范化为0.0.0.0:0。
// 此地址只是关联头，不是可拨号目标；后续每个数据报仍须有有效地址与非零端口。
func UDPAssociationDestination(dest M.Socksaddr) (M.Socksaddr, error) {
	if dest.Fqdn == "" && dest.Port == 0 && (!dest.Addr.IsValid() || dest.Addr.IsUnspecified()) {
		return M.ParseSocksaddr("0.0.0.0:0"), nil
	}
	if !dest.IsValid() || dest.Port == 0 || dest.Addr.IsUnspecified() {
		return M.Socksaddr{}, errors.New("UDP关联目标不合法")
	}
	return dest, nil
}
