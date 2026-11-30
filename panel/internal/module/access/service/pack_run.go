package service

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/access/repo"
)

// PackHotDays 是保持逐行的天数（含今天，UTC）：更早的日子由 PackOld 打包进 access_packed_daily。
// 入账只写 access_daily（热表）；迟到的旧窗口也先落热表，下一轮打包时并进当天的块。
const PackHotDays = 3

// PackResult 是一轮打包的结果。
type PackResult struct {
	Days  int   // 处理了几天
	Units int   // 打包了几个（账号, 日）
	Rows  int64 // 这些单元打包前的逐行行数
}

// PackOld 把早于热窗口的 access_daily 逐行数据，按（账号, 日）整批打包进 access_packed_daily 并删掉原行。
// 每个（账号, 日）一个事务：删出原行（DELETE … RETURNING，取的就是删的）、与已有的块合并、编码、写块——
// 任何一步失败整个单元回滚，原行还在；可以随时被打断（ctx 到期）与重跑，已打完的单元不会再被选中。
func (s *Service) PackOld(ctx context.Context, now time.Time) (PackResult, error) {
	var res PackResult
	cutoff := now.UTC().AddDate(0, 0, -(PackHotDays - 1)).Format(time.DateOnly)
	days, err := s.repo.PackableDays(ctx, cutoff)
	if err != nil {
		return res, err
	}
	for _, day := range days {
		uids, err := s.repo.PackableUIDs(ctx, day)
		if err != nil {
			return res, err
		}
		for _, uid := range uids {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			var n int
			if err := s.tx.Do(ctx, func(ctx context.Context) (err error) {
				n, err = s.packUnit(ctx, uid, day)
				return err
			}); err != nil {
				return res, fmt.Errorf("打包 %s 账号 %d: %w", day, uid, err)
			}
			if n > 0 {
				res.Units++
				res.Rows += int64(n)
			}
		}
		res.Days++
	}
	return res, nil
}

// packUnit 打包一个（账号, 日），返回取走的原行数。
func (s *Service) packUnit(ctx context.Context, uid int64, day string) (int, error) {
	rows, err := s.repo.TakeDaily(ctx, uid, day)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	old, err := s.repo.LoadPacked(ctx, uid, day)
	if err != nil {
		return 0, err
	}
	merged := rows
	if old != nil {
		prev, err := decodePack(old)
		if err != nil {
			return 0, err
		}
		merged = mergePack(prev, rows)
	}
	blob, err := encodePack(merged)
	if err != nil {
		return 0, err
	}
	if err := verifyPack(blob, merged); err != nil {
		return 0, err
	}
	seen := map[int64]bool{}
	var origins []int64
	for _, r := range merged {
		if !seen[r.OriginID] {
			seen[r.OriginID] = true
			origins = append(origins, r.OriginID)
		}
	}
	if err := s.repo.SavePacked(ctx, uid, day, len(merged), origins, blob); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// coldDaily 读范围内已打包的日子：解块、按来源与目标筛选，换成与热表同形的行。
func (s *Service) coldDaily(ctx context.Context, f repo.DailyFilter) ([]repo.DailyRead, error) {
	blobs, err := s.repo.PackedInRange(ctx, f.NodeUIDs, f.From, f.To)
	if err != nil || len(blobs) == 0 {
		return nil, err
	}
	dstFilter := strings.ToLower(f.Dst)
	type picked struct {
		uid int64
		day string
		row repo.PackRow
	}
	var hits []picked
	originIDs := map[int64]bool{}
	for _, b := range blobs {
		rows, err := decodePack(b.Blob)
		if err != nil {
			return nil, fmt.Errorf("账号 %d 日期 %s: %w", b.NodeUID, b.Day, err)
		}
		for _, r := range rows {
			if f.Src != "" && r.Src != f.Src {
				continue
			}
			if dstFilter != "" && !strings.Contains(strings.ToLower(r.Dst), dstFilter) {
				continue
			}
			hits = append(hits, picked{b.NodeUID, b.Day, r})
			originIDs[r.OriginID] = true
		}
	}
	if len(hits) == 0 {
		return nil, nil
	}
	ids := make([]int64, 0, len(originIDs))
	for id := range originIDs {
		ids = append(ids, id)
	}
	origins, err := s.repo.Origins(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]repo.OriginRead, len(origins))
	for _, o := range origins {
		byID[o.ID] = o
	}
	out := make([]repo.DailyRead, 0, len(hits))
	for _, h := range hits {
		o, ok := byID[h.row.OriginID]
		if !ok {
			return nil, fmt.Errorf("打包块里的字典号 %d 在字典表里找不到", h.row.OriginID)
		}
		sid, err := uuid.Parse(o.ServerID)
		if err != nil {
			return nil, err
		}
		network := "tcp"
		if h.row.UDP {
			network = "udp"
		}
		out = append(out, repo.DailyRead{
			ServerID: sid, NodeUID: h.uid, Day: h.day, Src: h.row.Src, Inbound: o.Inbound, Dst: h.row.Dst, Port: h.row.Port,
			Network: network, Conns: h.row.Conns, Fail: h.row.Fail, FirstAt: h.row.FirstAt, LastAt: h.row.LastAt, Minutes: h.row.Minutes,
		})
	}
	return out, nil
}

// sortDaily 与热表 SQL 的排序一致：日期新的在前，同日末次新的在前，再按账号、目标（字节序）、端口。
func sortDaily(rows []repo.DailyRead) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		switch {
		case a.Day != b.Day:
			return a.Day > b.Day
		case !a.LastAt.Equal(b.LastAt):
			return a.LastAt.After(b.LastAt)
		case a.NodeUID != b.NodeUID:
			return a.NodeUID < b.NodeUID
		case a.Dst != b.Dst:
			return a.Dst < b.Dst
		}
		return a.Port < b.Port
	})
}

// verifyPack 把刚编好的块解开与原行逐字段比对：打包是先删原行再写块，任何编码缺陷都不许落成「原行没了、块不对」，
// 比对不过整个单元回滚（原行还在）。
func verifyPack(blob []byte, want []repo.PackRow) error {
	got, err := decodePack(blob)
	if err != nil {
		return err
	}
	w := slices.Clone(want)
	slices.SortFunc(w, cmpPackRow)
	if len(got) != len(w) {
		return fmt.Errorf("打包校验：解出 %d 行，应为 %d 行", len(got), len(w))
	}
	for i := range w {
		g, x := got[i], w[i]
		if g.OriginID != x.OriginID || g.Src != x.Src || g.Dst != x.Dst || g.Port != x.Port || g.UDP != x.UDP || g.Conns != x.Conns || g.Fail != x.Fail ||
			!g.FirstAt.Equal(x.FirstAt) || !g.LastAt.Equal(x.LastAt) || !bytes.Equal(g.Minutes, x.Minutes) {
			return fmt.Errorf("打包校验：第 %d 行与原行不一致", i)
		}
	}
	return nil
}
