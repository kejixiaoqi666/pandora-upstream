package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// 发版兜底的时钟：GitHub 对这个仓库的 schedule 触发越拖越晚（cache-gc 每天 03:23 的 cron 12-11 晚了 16 个半小时），
// 每 30 分钟一次的 auto-release.yml、release-watch.yml 一次都没落下来，重交与 stuck、unclaimed、ready、核验的兜底都形同虚设。
// 所以由探测站每 30 分钟用 workflow_dispatch 在 main 上各触发一次（token 只给这个仓库 Actions: write），
// 触发不了就记成一项检查、走 Telegram 与值班告诉人，不再悄悄断掉。workflow 里的 schedule 留着，落下来也无害。

var cadDispatch = cadence{30 * time.Minute, 5 * time.Minute}

// dispatchWorkflows 是要定时触发的 workflow，先 auto-release（重交）再 release-watch（读它之后的标签）。
var dispatchWorkflows = []string{"auto-release.yml", "release-watch.yml"}

// dispatchCheck 在 main 上触发每个 workflow 一次：都回 2xx 算通。消息里不带 token。
func (p *prober) dispatchCheck(ctx context.Context) result {
	r := result{Key: "dispatch", Kind: "dispatch", Name: "定时触发发版兜底", Need: 2, State: stateOK}
	var bad []string
	for _, wf := range dispatchWorkflows {
		url := fmt.Sprintf("%s/repos/%s/actions/workflows/%s/dispatches", p.cfg.GitHubAPI, p.cfg.ReleaseRepo, wf)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte(`{"ref":"main"}`)))
		if err != nil {
			bad = append(bad, wf+" "+errText(err))
			continue
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("Authorization", "Bearer "+p.cfg.DispatchToken)
		req.Header.Set("User-Agent", userAgent)
		resp, err := p.client.Do(req)
		if err != nil {
			bad = append(bad, wf+" "+errText(err))
			continue
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			bad = append(bad, fmt.Sprintf("%s 回 %d", wf, resp.StatusCode))
		}
	}
	if len(bad) > 0 {
		r.State = stateDown
		r.Message = "触发不了：" + strings.Join(bad, "；") + "。重交与发版兜底不会按时跑（401、403 多半是 WATCH_DISPATCH_TOKEN 过期或权限不够，要 Actions: write）"
	}
	return r
}
