把这个线程的改动交付进 dev。分支规矩见根 AGENTS.md「仓库约定」，检查与 CI 见 verify skill。

1. 工作分支：还在 dev 上就从当前提交切一条 `<类型>/<短名>`（类型用 feat、fix、docs、ci、chore）。没提交的改动按 verify skill「提交说明与 PR 描述」写好说明再提交。
2. 垫到最新：`git fetch origin && git rebase origin/dev`。冲突只是位置或格式的自己解；要在两种行为之间取舍的（比如别的线程改了同一段逻辑），停下来问我。
3. 快速检查：按 verify skill 先跑改到部分的快循环（Go 用 `bash .agents/skills/verify/be-check.sh`，前端用「前端快循环」三条，pdnd 跑改到的包），再补本地层表里只有这次改到才要的检查（迁移往返、`-tags dev`、depguardgen、部署脚本测试、改了说明就跑 `bash .github/scripts/docs-check.sh`）。不跑全仓库测试、`-race` 全量、冒烟和 Playwright，那些交给 dev 上的 CI。红了就修，修完重跑红的那一项。
4. 审查一轮：承重改动（认证、权限、钱、迁移、节点通道、安装发版与生产脚本、密钥与安全防护，判断见 reviewing-changes skill「承重怎么判断」）按 reviewing-changes skill 调一次 oracle 工具（跑在 GPT-6.3 Astra 上，只读看本地工作树，不用先推分支）只审一轮、只找致命问题，逐条核实它的报告后再往下走；我们自己不审自己的改动。oracle 用不了（插件没加载、重新加载配置后还没有）时，照 reviewing-changes skill「谁来审」退回：先推工作分支，开一个审查线程（`model` 只能填 `openai/gpt-6.3-astra`，不换版本），报告发回本线程后再往下走。致命的修完就往下走，小建议照 reviewing-changes skill「收回报告」第 3 条处理（不攒清单）。普通改动不审，第 3 步的检查和测试过了就往下走。
5. 合进 dev：`git push origin HEAD:dev`（普通推送）。被拒说明 dev 又往前走了，回到第 2 步，rebase 后只重跑受冲突影响的检查。不用 `--force`，不碰 main。改动大、几个线程同时碰同一块代码、或关键检查本地跑不了的，先推工作分支、`gh pr create --base dev --draft`，PR 描述末尾单独一行 `Amp-Thread-ID: <本线程链接>`，等 PR 上的 CI 全绿再按本步推 dev。
6. 跟 CI：推完、结束这一轮之前订阅 dev 上这次推送的提交的 CI（`amp.create_github_subscription`，`filter_kind: 'ci'`，`automatic: true`，`branch: 'dev'`，`commit_sha` 填推上去的 sha），结论回到线程里，不轮询。绿了照 verify skill「合进 dev 之后」第 0 步（自动发版开着就什么都不做，关着开发版运行）；红了按 ci-triage skill 查，是这次改动引起的就往前加提交修，再推、再订阅；不回退 dev 的历史。

停下来问我的情况：第 2 步要取舍的冲突、gitleaks 命中、审查发现的致命问题要改产品规则才能修。别的照做，不用问。

发版不在这里：dev 绿了以后，release skill 的定时任务会自动把它发进 main 和 Release，再自动升级生产、升完通知我；出事由升级脚本自动回滚；带不在事务里的迁移、又没登记专项验证的版本不上线（release skill）。

做完告诉我：推进 dev 的提交（带链接）、跑了哪些检查、有没有审查（调了 oracle，或退回的审查线程链接）和结论、CI 结果。CI 还没出结论时先报前三样，出了结论再补一句。

7. 跟到生产：CI 绿了不结束，照 verify skill「合进 dev 之后」停着等发版流水线的「已在生产」消息，再用只读账号看一下（承重改动、修报错的一小时后再看一次），没事就停下（不归档、不 snooze，根 AGENTS.md「常驻任务与自动化」第 4 条）；没好就接着修。
