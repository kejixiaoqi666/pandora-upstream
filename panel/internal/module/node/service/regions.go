package service

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// RegionCount 是一个地区的在用节点数；Code 是两位大写国家代码。
type RegionCount struct {
	Code  string
	Nodes int
}

// RegionCounts 按地区数在用节点（官网首页「覆盖地区」用）：地区取节点的国家代码，没填时取名字开头的国旗；
// 都没有的节点不算，CN（境内入口）不算。按节点数从多到少，同数按代码。
func (s *Service) RegionCounts(ctx context.Context) ([]RegionCount, error) {
	rows, err := s.repo.ActiveNodeCountries(ctx)
	if err != nil {
		return nil, err
	}
	return countRegions(rows), nil
}

func countRegions(rows []repo.NodeCountry) []RegionCount {
	counts := map[string]int{}
	for _, r := range rows {
		code := ""
		if r.CountryCode != nil {
			code = strings.ToUpper(strings.TrimSpace(*r.CountryCode))
		}
		if code == "" {
			code = flagCode(r.Name)
		}
		if len(code) != 2 || code == "CN" {
			continue
		}
		counts[code]++
	}
	out := make([]RegionCount, 0, len(counts))
	for c, n := range counts {
		out = append(out, RegionCount{Code: c, Nodes: n})
	}
	slices.SortFunc(out, func(a, b RegionCount) int {
		if a.Nodes != b.Nodes {
			return b.Nodes - a.Nodes
		}
		return cmp.Compare(a.Code, b.Code)
	})
	return out
}

// flagCode 取名字开头的国旗 emoji（两个区域指示符）对应的国家代码；不是国旗开头返回空串。
func flagCode(name string) string {
	name = strings.TrimSpace(name)
	var code []byte
	for range 2 {
		r, size := utf8.DecodeRuneInString(name)
		if r < 0x1F1E6 || r > 0x1F1FF {
			return ""
		}
		code = append(code, byte('A'+(r-0x1F1E6)))
		name = name[size:]
	}
	return string(code)
}
