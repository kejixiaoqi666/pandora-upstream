package main

import (
	"context"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

var panelRef = regexp.MustCompile(`^refs/tags/prod(-failed)?/v[0-9]+\.[0-9]+\.[0-9]+$`)
var tagSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
var panelSubject = regexp.MustCompile(`^面板回执 [0-9a-f]{40} pandora-upgrade-[0-9]{8}T[0-9]{6}Z (ok|failed|rolled-back)(\n\nfirst_ready=[0-9]{10})?$`)

func quietPanel(at time.Time) bool {
	h := at.UTC().Add(8 * time.Hour).Hour()
	return h >= 23 || h < 8
}

// 两个命名空间都读全才建基线。标签只追加，不用版本号或时间水位（旧版也可能刚回滚）。
func (p *prober) panelRefs(ctx context.Context, base string) (map[string]string, error) {
	tags := map[string]string{}
	for _, prefix := range []string{"prod/v", "prod-failed/v"} {
		var refs []struct {
			Ref    string
			Object struct{ Type, SHA string }
		}
		if err := p.getJSON(ctx, base+"/git/matching-refs/tags/"+prefix, &refs); err != nil {
			return nil, err
		}
		if refs == nil {
			return nil, fmt.Errorf("%s 标签列表缺失", prefix)
		}
		for _, r := range refs {
			if !panelRef.MatchString(r.Ref) || r.Object.Type != "tag" {
				continue
			}
			if !tagSHA.MatchString(r.Object.SHA) {
				return nil, fmt.Errorf("%s 附注对象编号无效", r.Ref)
			}
			tags[strings.TrimPrefix(r.Ref, "refs/tags/")] = r.Object.SHA
		}
	}
	return tags, nil
}

type panelResult struct {
	tag, status string
	at          time.Time
}

// 只接受 panel-receipt.sh 写的回执。跳过、冻结等也用 prod-failed/，不能当成机器回滚。
func (p *prober) panelResults(ctx context.Context, base string, seen map[string]string) ([]panelResult, map[string]string) {
	refs, err := p.panelRefs(ctx, base)
	if err != nil {
		log.Printf("读不到面板结果标签：%v", err)
		return nil, nil
	}
	var results []panelResult
	// 常态每轮 5 次公开 API；积压每轮最多再读 6 个对象，优先失败。
	budget := 6
	for _, name := range slices.Sorted(maps.Keys(refs)) {
		if seen[name] != "" {
			continue
		}
		result := panelResult{tag: name, status: "历史"}
		if seen != nil {
			if budget == 0 {
				break
			}
			budget--
			var tag struct {
				Tag, Message string
				Tagger       struct{ Date time.Time }
			}
			if err := p.getJSON(ctx, base+"/git/tags/"+refs[name], &tag); err != nil {
				log.Printf("读不到 %s：%v", name, err)
				continue
			}
			if tag.Tag != name || tag.Tagger.Date.IsZero() {
				log.Printf("%s 附注不完整", name)
				continue
			}
			result.at = tag.Tagger.Date
			result.status = "非回执"
			parts := panelSubject.FindStringSubmatch(strings.TrimSpace(tag.Message))
			if parts != nil && (parts[2] == "" || parts[1] == "ok") && (parts[1] == "ok") == strings.HasPrefix(name, "prod/") {
				result.status = parts[1]
			}
		}
		results = append(results, result)
	}
	return results, refs
}

type receiptRun struct {
	ID         int64
	Conclusion string
}

func (m *monitor) checkReceipts(ctx context.Context, now time.Time) {
	base := m.cfg.GitHubAPI + "/repos/" + m.cfg.ReleaseRepo
	var runs struct {
		Runs []receiptRun `json:"workflow_runs"`
	}
	err := m.p.getJSON(ctx, base+"/actions/workflows/panel-receipt.yml/runs?status=completed&per_page=30", &runs)
	if err != nil {
		log.Printf("读不到 Panel receipt：%v", err)
	}
	m.mu.Lock()
	seen := maps.Clone(m.st.PanelTags)
	m.mu.Unlock()
	results, refs := m.p.panelResults(ctx, base, seen)
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.st
	if err == nil && runs.Runs != nil {
		initial := s.ReceiptFailures == nil
		if initial {
			s.ReceiptFailures = map[int64]bool{}
		}
		for i, r := range runs.Runs {
			if r.ID <= 0 || s.ReceiptFailures[r.ID] {
				continue
			}
			switch r.Conclusion {
			case "failure", "timed_out", "action_required", "startup_failure":
				s.ReceiptFailures[r.ID] = true
				if !initial || i == 0 {
					m.n.direct(s, now, "receipt-error", fmt.Sprintf("🔴 Panel receipt 工作流失败（%s），面板回执可能未写入。\nhttps://github.com/%s/actions/runs/%d", r.Conclusion, m.cfg.ReleaseRepo, r.ID))
				}
			}
		}
	}
	if refs != nil && s.PanelTags == nil {
		s.PanelTags = map[string]string{}
	}
	for _, r := range results {
		s.PanelTags[r.tag] = r.status
		_, version, _ := strings.Cut(r.tag, "/")
		label := ""
		switch r.status {
		case "ok":
			if quietPanel(r.at) || refs["prod-failed/"+version] != "" || s.PanelTags["prod-failed/"+version] != "" {
				continue
			}
			label = "🟢 升级成功"
		case "failed":
			label = "🔴 升级失败"
		case "rolled-back":
			label = "🔴 已回滚"
		default:
			continue
		}
		m.n.direct(s, now, r.tag, fmt.Sprintf("面板 %s：%s。业务效果需另行核验。", version, label))
	}
	// 去重和待发同一次改名落盘。先核对最新失败标签，再重试之前没送成的成功通知。
	if err := s.save(); err != nil {
		log.Printf("回执写盘失败：%v", err)
		return
	}
	m.n.flushDirect(ctx, s, now, refs)
	if err := s.save(); err != nil {
		log.Printf("回执写盘失败：%v", err)
	}
}
