// Package geosite 解析 v2fly 社区域名表（github.com/v2fly/domain-list-community 发布的 dlc.dat，MIT 许可），
// 按分类展开成完整域名、后缀与关键字。分流的「域名分类」（geosite）条件由面板展开成规则集下发，节点不带这份库
// （node/service/geosite.go）。
//
// dlc.dat 是 protobuf（v2fly routercommon.GeoSiteList），只认用到的字段，其余跳过：
//
//	GeoSiteList { repeated GeoSite entry = 1; }
//	GeoSite     { string country_code = 1; repeated Domain domain = 2; }
//	Domain      { Type type = 1; string value = 2; repeated Attribute attribute = 3; }
//	Attribute   { string key = 1; ... }
//
// include 在发布时已经展开，这里不处理。
package geosite

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
)

// 解析上限：远超实测规模（2026-11 约 1500 个分类、11 万条），防坏数据把内存撑爆。
const (
	maxCategories = 20000
	maxEntries    = 2_000_000
	maxNameLen    = 128
	maxValueLen   = 1024
)

// 条目类型（routercommon.Domain.Type）。
const (
	typePlain  = 0 // 关键字（子串）
	typeRegex  = 1 // 正则：节点不支持，展开时跳过
	typeDomain = 2 // 域名及其子域（后缀）
	typeFull   = 3 // 完整域名
)

// ErrBadData 表示数据不是合法的 dlc.dat。
var ErrBadData = errors.New("geosite 数据格式不对")

type entry struct {
	typ   uint64
	value string
	attrs []string
}

// List 是解析好的域名表，只读、可并发使用。
type List struct {
	cats    map[string][]entry
	entries int
}

// Categories 返回分类数。
func (l *List) Categories() int { return len(l.cats) }

// Entries 返回全部分类的条目总数。
func (l *List) Entries() int { return l.entries }

// Expanded 是一个分类展开后的结果（各自去重、排序）；Regex 是跳过的正则条目数。
type Expanded struct {
	Domain, Suffix, Keyword []string
	Regex                   int
}

// Empty 报告展开结果里是否没有节点能用的条目。
func (e Expanded) Empty() bool { return len(e.Domain)+len(e.Suffix)+len(e.Keyword) == 0 }

// Expand 展开分类 name（小写）；attr 非空时只取带这个属性的条目（v2fly 的 name@attr）。分类不存在时 ok 为 false。
func (l *List) Expand(name, attr string) (Expanded, bool) {
	es, ok := l.cats[name]
	if !ok {
		return Expanded{}, false
	}
	var out Expanded
	for _, e := range es {
		if attr != "" && !slices.Contains(e.attrs, attr) {
			continue
		}
		switch e.typ {
		case typePlain:
			out.Keyword = append(out.Keyword, e.value)
		case typeDomain:
			out.Suffix = append(out.Suffix, e.value)
		case typeFull:
			out.Domain = append(out.Domain, e.value)
		default:
			out.Regex++
		}
	}
	for _, p := range []*[]string{&out.Domain, &out.Suffix, &out.Keyword} {
		slices.Sort(*p)
		*p = slices.Compact(*p)
	}
	return out, true
}

// Parse 解析 dlc.dat。分类名与条目统一成小写；同名分类合并。
func Parse(b []byte) (*List, error) {
	l := &List{cats: map[string][]entry{}}
	err := eachField(b, func(num protowire.Number, typ protowire.Type, v []byte) error {
		if num == 1 && typ == protowire.BytesType {
			return l.addSite(v)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(l.cats) == 0 {
		return nil, fmt.Errorf("%w: 没有任何分类", ErrBadData)
	}
	return l, nil
}

func (l *List) addSite(b []byte) error {
	var name string
	var es []entry
	err := eachField(b, func(num protowire.Number, typ protowire.Type, v []byte) error {
		switch {
		case num == 1 && typ == protowire.BytesType:
			name = strings.ToLower(string(v))
		case num == 2 && typ == protowire.BytesType:
			e, err := parseEntry(v)
			if err != nil {
				return err
			}
			es = append(es, e)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if name == "" || len(name) > maxNameLen {
		return fmt.Errorf("%w: 分类名为空或过长", ErrBadData)
	}
	if _, dup := l.cats[name]; !dup && len(l.cats) >= maxCategories {
		return fmt.Errorf("%w: 分类超过 %d 个", ErrBadData, maxCategories)
	}
	if l.entries += len(es); l.entries > maxEntries {
		return fmt.Errorf("%w: 条目超过 %d 条", ErrBadData, maxEntries)
	}
	l.cats[name] = append(l.cats[name], es...)
	return nil
}

func parseEntry(b []byte) (entry, error) {
	var e entry
	err := eachField(b, func(num protowire.Number, typ protowire.Type, v []byte) error {
		switch {
		case num == 1 && typ == protowire.VarintType:
			e.typ, _ = protowire.ConsumeVarint(v)
		case num == 2 && typ == protowire.BytesType:
			e.value = strings.ToLower(strings.TrimSpace(string(v)))
		case num == 3 && typ == protowire.BytesType:
			return eachField(v, func(num protowire.Number, typ protowire.Type, v []byte) error {
				if num == 1 && typ == protowire.BytesType && len(v) > 0 {
					e.attrs = append(e.attrs, strings.ToLower(string(v)))
				}
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return entry{}, err
	}
	if e.typ > typeFull {
		return entry{}, fmt.Errorf("%w: 未知的条目类型 %d", ErrBadData, e.typ)
	}
	if e.value == "" || len(e.value) > maxValueLen {
		return entry{}, fmt.Errorf("%w: 条目为空或过长", ErrBadData)
	}
	return e, nil
}

// eachField 逐个字段回调：bytes 字段给内容，varint 字段给原始编码（回调自己 ConsumeVarint），其他类型跳过。
func eachField(b []byte, fn func(protowire.Number, protowire.Type, []byte) error) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return fmt.Errorf("%w: %v", ErrBadData, protowire.ParseError(n))
		}
		b = b[n:]
		var v []byte
		switch typ {
		case protowire.BytesType:
			v, n = protowire.ConsumeBytes(b)
		case protowire.VarintType:
			_, n = protowire.ConsumeVarint(b)
			if n >= 0 {
				v = b[:n]
			}
		default:
			n = protowire.ConsumeFieldValue(num, typ, b)
		}
		if n < 0 {
			return fmt.Errorf("%w: %v", ErrBadData, protowire.ParseError(n))
		}
		b = b[n:]
		if v == nil && typ != protowire.BytesType {
			continue
		}
		if err := fn(num, typ, v); err != nil {
			return err
		}
	}
	return nil
}
