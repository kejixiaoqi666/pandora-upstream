package service

import (
	"context"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/aegispanel/aegis/internal/pkg/integrity"
)

// 名字只认数字+G/GB/GiB/T/TB/TiB；不把 Gbps 当流量。多份不同额度不判，避免推测商品规则。
var planNameTrafficRe = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*([gt])(?:i?b)?`)

type namedTraffic struct{ binary, decimal float64 }

func planNameTraffic(name string) (namedTraffic, bool) {
	var got namedTraffic
	found := false
	for _, idx := range planNameTrafficRe.FindAllStringSubmatchIndex(name, -1) {
		if idx[0] > 0 {
			r := []rune(name[:idx[0]])
			if unicode.IsDigit(r[len(r)-1]) || r[len(r)-1] == '.' {
				continue
			}
		}
		if idx[1] < len(name) {
			c := name[idx[1]]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
				continue
			}
		}
		v, err := strconv.ParseFloat(name[idx[2]:idx[3]], 64)
		if err != nil || v <= 0 {
			continue
		}
		b, d := v*(1<<30), v*1e9
		if strings.EqualFold(name[idx[4]:idx[5]], "t") {
			b, d = v*(1<<40), v*1e12
		}
		next := namedTraffic{b, d}
		if found && got != next {
			return namedTraffic{}, false
		}
		got, found = next, true
	}
	return got, found
}

// trafficMatchesName 保留名字里的 G/T 量纲：1 TB 的十进制是 10¹²，不是 1024×10⁹。
func trafficMatchesName(limit *int64, named namedTraffic) bool {
	if limit == nil {
		return false
	}
	have := float64(*limit)
	const tolerance = 1 << 20
	return math.Abs(have-named.binary) < tolerance || math.Abs(have-named.decimal) < tolerance
}

// CheckPlanNameTraffic 只读报警：发布套餐的名字明确写了流量，与当前版本额度不符或不限流量。
// 单位/名字仍有人工语义（如 4G），此检查不能作为自动修数据的依据。
func (s *Service) CheckPlanNameTraffic(ctx context.Context) (integrity.Result, error) {
	rows, err := s.repo.PlanTrafficRows(ctx, MetricTraffic)
	if err != nil {
		return integrity.Result{}, err
	}
	out := integrity.Result{Sample: []string{}}
	for _, r := range rows {
		named, ok := planNameTraffic(r.Name)
		if !ok || trafficMatchesName(r.TrafficBytes, named) {
			continue
		}
		out.Count++
		if len(out.Sample) < integrity.SampleLimit {
			out.Sample = append(out.Sample, r.ID)
		}
	}
	return out, nil
}
