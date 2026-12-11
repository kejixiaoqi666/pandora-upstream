package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// 发版兜底的纯查询：读 .github/workflows/release-watch.yml 最近一次成功的 run 的结论（最后一步叫「结论 <结论>」，
// 结论的含义见那份 workflow），该叫醒时推一条 release 告警，值班插件据此开一次发版运行或接手线程。
// 仓库公开，GitHub API 不带令牌（每小时 60 次；这里 15 分钟 2 次）。

var releaseVerdictRe = regexp.MustCompile(`^(none|(ready|stuck|unclaimed):[0-9A-Za-z.]{1,40})$`)

// releaseVerdict 返回最近一次成功的 release-watch run 的 id 与结论；还没有成功的 run 时 id 为 0。
func (p *prober) releaseVerdict(ctx context.Context) (int64, string, error) {
	base := p.cfg.GitHubAPI + "/repos/" + p.cfg.ReleaseRepo + "/actions"
	var runs struct {
		Runs []struct {
			ID int64 `json:"id"`
		} `json:"workflow_runs"`
	}
	if err := p.getJSON(ctx, base+"/workflows/release-watch.yml/runs?status=success&per_page=1", &runs); err != nil || len(runs.Runs) == 0 {
		return 0, "", err
	}
	id := runs.Runs[0].ID
	var jobs struct {
		Jobs []struct {
			Steps []struct {
				Name       string `json:"name"`
				Conclusion string `json:"conclusion"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	if err := p.getJSON(ctx, fmt.Sprintf("%s/runs/%d/jobs", base, id), &jobs); err != nil {
		return 0, "", err
	}
	for _, j := range jobs.Jobs {
		for _, s := range j.Steps {
			if v, ok := strings.CutPrefix(s.Name, "结论 "); ok && s.Conclusion == "success" && releaseVerdictRe.MatchString(v) {
				return id, v, nil
			}
		}
	}
	return id, "", fmt.Errorf("run %d 里没有结论", id)
}

func (p *prober) getJSON(ctx context.Context, url string, v any) error {
	resp, body, err := p.get(ctx, url, false, 1<<20)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s 回 %d", url, resp.StatusCode)
	}
	return json.Unmarshal(body, v)
}

// releaseWake 记下一次 run 的结论，返回这一次该叫醒发版运行的结论（不叫醒时空）：同一个 run 只看一次；
// ready 要连续两次 run 都是同一个提交（自动发版或改动线程开的发版运行是主路，兜底晚一个小时）；stuck、unclaimed 一次就叫；
// 同一个结论 7 天内只叫一次（叫醒的运行接不住就会 notify_user，不靠再叫）。
func (s *store) releaseWake(now time.Time, runID int64, verdict string) string {
	if runID == 0 || runID == s.RelRun {
		return ""
	}
	s.RelRun = runID
	if s.RelWoken == nil {
		s.RelWoken = map[string]time.Time{}
	}
	for v, t := range s.RelWoken {
		if now.Sub(t) >= 7*24*time.Hour {
			delete(s.RelWoken, v)
		}
	}
	ready := strings.HasPrefix(verdict, "ready:")
	switch {
	case verdict == "" || verdict == "none":
		s.RelReady = ""
		return ""
	case !s.RelWoken[verdict].IsZero():
		return ""
	case ready && s.RelReady != verdict:
		s.RelReady = verdict
		return ""
	}
	s.RelReady = ""
	s.RelWoken[verdict] = now
	return verdict
}

// checkRelease 读结论，该叫醒时推一条 release 告警。读不到只记日志，下一轮再读（发版主路是 auto-release.yml 或改动线程，不靠这里）。
func (m *monitor) checkRelease(ctx context.Context, now time.Time) {
	id, v, err := m.p.releaseVerdict(ctx)
	if err != nil {
		log.Printf("读不到发版兜底的结论：%v", err)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if w := m.st.releaseWake(now, id, v); w != "" {
		c := change{Check: "release", Kind: "release", Name: "发版兜底", State: stateDown, Previous: stateOK, Since: now, Message: w}
		m.st.Events = append(m.st.Events, c)
		m.n.queue(m.st, now, []change{c})
		if left := m.n.flush(ctx, m.st, now); left > 0 {
			log.Printf("还有 %d 条告警没推送成功，下一轮重试", left)
		}
	}
	if err := m.st.save(); err != nil {
		log.Printf("状态写盘失败：%v", err)
	}
}
