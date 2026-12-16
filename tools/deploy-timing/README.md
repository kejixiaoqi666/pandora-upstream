# 面板部署耗时

在 shiheishan/pandora 仓库根目录运行，需 Python 3.9+、Git、已登录且能读 Actions 与仓库内容的 `gh`。只读 origin 和 GitHub，不登录生产机，不更新本地引用。

```sh
python3 tools/deploy-timing/timing.py -n 10
python3 -B -m unittest discover -s tools/deploy-timing
```

按远端 `prod/` 附注时间倒序取最近 N 次「面板回执 … ok」，排除同版有 `prod-failed/` 的回滚、旧格式和手工补录。样本不足就显示实际数量。版本标签与 prod 必须指向同一提交。只统计已成功收件的版本，不能反映未收件、失败或尚在等待的部署。

各列以秒计。CI 绿取该提交 dev push 每个 workflow 最新 run 的最后更新时间中最晚的一次，要求全部 success、neutral 或 skipped，且至少一次 success。它只代表可查到的同提交推送，不重建跨提交发布闸。Release 取同版同提交唯一成功的 release.yml 标签推送，从创建到最后更新，含排队。GitHub 更新时间近似完成时间；若 CI 更新晚于 Release 创建，原绿灯时间视为未知。

端到端从 GitHub 仓库活动里 `refs/heads/dev` 的推送时间算起，只认唯一一次普通推送的头提交与发布提交相同。合批中间提交、重复推送、强推或缺记录不推算。首次 ready 取新版两个 readyz 和 worker 首次一起通过检查的时间（秒），upgrade 取 `wait_ready`，install 取目标包安装器内层检查。它是首次观测值，受探针间隔和机器时钟影响。

单元启动取升级单元名的 UTC 时间，prod 取收件方制作标签的时间，包含稳定检查、签名、等待收件等延迟。成功签名回执 v2 只增加 `first_ready` 秒数，收件方写入标签正文。先更新收件方和探测站，再由运维更新机器上的签名脚本；旧签名器、旧安装器、时间不在单元启动到收件之间均记未知，不影响独立的 prod 统计。保留夜间和长等待；相邻段中位数不能相加得到全程中位数。

区间缺端点或倒序显示未知，逐段排除并计数。中位数取中间值（偶数取两者均值），P95 取升序第 ceil(0.95 × 有效数) 个，少于 20 条时就是最大值。达标率分母为该段有效数，900 秒算达标。
