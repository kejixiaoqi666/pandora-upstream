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
var pullStuckRe = regexp.MustCompile(`^pandora-upgrade-[0-9]{8}T[0-9]{6}Z,(v[0-9]+\.[0-9]+\.[0-9]+),stuck$`)

// 上线核验的结论（同一个 run 的「核验 <结论>」步骤），三态：none 全部核过；unverified:<版本> 有人没核验；
// error 核验程序出错（release-watch 重试 3 次仍错），单独推 verify-error，不当成 none
var verifyVerdictRe = regexp.MustCompile(`^(none|error|unverified:[0-9A-Za-z.]{1,40})$`)

// relStale：release-watch 每 30 分钟跑一次，最近一次成功的 run 超过 2 小时，就是兜底自己停了或一直失败
const relStale = 2 * time.Hour

// releaseVerdict 返回最近一次成功的 release-watch run 的 id、建立时间、发版结论与核验结论（没有核验步骤时空）；
// 还没有成功的 run 时 id 为 0。
func (p *prober) releaseVerdict(ctx context.Context) (int64, time.Time, string, string, []string, error) {
	base := p.cfg.GitHubAPI + "/repos/" + p.cfg.ReleaseRepo + "/actions"
	var runs struct {
		Runs []struct {
			ID        int64     `json:"id"`
			CreatedAt time.Time `json:"created_at"`
		} `json:"workflow_runs"`
	}
	if err := p.getJSON(ctx, base+"/workflows/release-watch.yml/runs?status=success&per_page=1", &runs); err != nil || len(runs.Runs) == 0 {
		return 0, time.Time{}, "", "", nil, err
	}
	id, at := runs.Runs[0].ID, runs.Runs[0].CreatedAt
	var jobs struct {
		Jobs []struct {
			Steps []struct {
				Name       string `json:"name"`
				Conclusion string `json:"conclusion"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	if err := p.getJSON(ctx, fmt.Sprintf("%s/runs/%d/jobs", base, id), &jobs); err != nil {
		return 0, time.Time{}, "", "", nil, err
	}
	var verdict, verify string
	var waits []string
	for _, j := range jobs.Jobs {
		for _, s := range j.Steps {
			if s.Conclusion != "success" {
				continue
			}
			if v, ok := strings.CutPrefix(s.Name, "结论 "); ok && releaseVerdictRe.MatchString(v) {
				verdict = v
			}
			if v, ok := strings.CutPrefix(s.Name, "核验 "); ok && verifyVerdictRe.MatchString(v) {
				verify = v
			}
			if v, ok := strings.CutPrefix(s.Name, "样本 "); ok {
				waits = append(waits, strings.Split(v, ",")...)
			}
		}
	}
	if verdict == "" {
		return id, at, "", "", nil, fmt.Errorf("run %d 里没有结论", id)
	}
	return id, at, verdict, verify, waits, nil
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
	return s.wakeVerdict(now, verdict)
}

// 心跳与定时兜底共用结论去重，心跳不占用 run 编号。
func (s *store) wakeVerdict(now time.Time, verdict string) string {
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

// verifyWake 返回这一次该叫醒的核验结论（不叫醒时空）：unverified 与 error 一次就叫，同一个结论 7 天内只叫一次
// （结论带缺口里最新的版本，新上线的版本又有缺口时再叫）；核验程序恢复（none 或 unverified）后清掉 error，再坏再叫。
// 只在 releaseWake 看到新 run 后调，过期清理在那里做。
func (s *store) verifyWake(now time.Time, verdict string) string {
	if verdict != "error" {
		delete(s.RelWoken, "error")
	}
	if !(verdict == "error" || strings.HasPrefix(verdict, "unverified:")) || !s.RelWoken[verdict].IsZero() {
		return ""
	}
	s.RelWoken[verdict] = now
	return verdict
}

// staleWake：最近一次成功的 release-watch run 超过 relStale 还没读到更新的（兜底停了、一直失败或读不到 GitHub），
// 返回该推的消息；同一段停摆只推一次。
func (s *store) staleWake(now time.Time) string {
	if s.RelSeen.IsZero() {
		s.RelSeen = now
	}
	if now.Sub(s.RelSeen) <= relStale {
		return ""
	}
	key := fmt.Sprintf("stale:%d", s.RelSeen.Unix())
	if s.RelWoken == nil {
		s.RelWoken = map[string]time.Time{}
	}
	if !s.RelWoken[key].IsZero() {
		return ""
	}
	s.RelWoken[key] = now
	return fmt.Sprintf("error：release-watch 自 %s 起没有 2 小时内的成功 run，发版兜底与上线核验都没在查", s.RelSeen.UTC().Format(time.RFC3339))
}

// checkRelease 读结论，该叫醒时推一条 release、verify 或 verify-error 告警。读不到只记日志，下一轮再读；连续读不到超过
// relStale 推 verify-error（12-12 定：查不到不等于正常）。verify-error 归开发：值班插件开修复线程，不开核验接手。
func (m *monitor) checkRelease(ctx context.Context, now time.Time) {
	id, at, v, vv, waits, err := m.p.releaseVerdict(ctx)
	if err != nil {
		log.Printf("读不到发版兜底的结论：%v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var cs []change
	if err == nil {
		if id != 0 && now.Sub(at) <= relStale {
			m.st.RelSeen = now
		}
		newRun := id != 0 && id != m.st.RelRun
		if w := m.st.releaseWake(now, id, v); w != "" {
			cs = append(cs, change{Check: "release", Kind: "release", Name: "发版兜底", State: stateDown, Previous: stateOK, Since: now, Message: w})
		}
		if newRun {
			if !at.After(now) && now.Sub(at) <= relStale {
				cs = append(cs, m.st.sampleChanges(now, waits)...)
			}
			switch w := m.st.verifyWake(now, vv); {
			case w == "error":
				cs = append(cs, change{Check: "verify-error", Kind: "verify-error", Name: "上线核验程序", State: stateDown, Previous: stateOK, Since: now,
					Message: "error：release.sh unverified 重试 3 次仍出错，核验缺口查不出来"})
			case w != "":
				cs = append(cs, change{Check: "verify", Kind: "verify", Name: "上线核验", State: stateDown, Previous: stateOK, Since: now, Message: w})
			}
		}
	}
	if w := m.st.staleWake(now); w != "" {
		cs = append(cs, change{Check: "verify-error", Kind: "verify-error", Name: "上线核验程序", State: stateDown, Previous: stateOK, Since: now, Message: w})
	}
	// 一条告警只带一项：值班插件按单项分流（release 开发版运行或接手，verify 开核验接手，verify-error 开修复线程）
	for _, c := range cs {
		m.st.Events = append(m.st.Events, c)
		m.n.queue(m.st, now, []change{c})
	}
	if len(cs) > 0 {
		if left := m.n.flush(ctx, m.st, now); left > 0 {
			log.Printf("还有 %d 条告警没推送成功，下一轮重试", left)
		}
	}
	if err := m.st.save(); err != nil {
		log.Printf("状态写盘失败：%v", err)
	}
}
