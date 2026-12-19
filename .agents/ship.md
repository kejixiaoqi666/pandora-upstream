把这个线程的改动交付进 dev。分支规矩见根 AGENTS.md「仓库约定」，检查与 CI 见 verify skill。

1. 工作分支：还在 dev 上就从当前提交切一条 `<类型>/<短名>`（类型用 feat、fix、docs、ci、chore）。没提交的改动按 verify skill「提交说明与 PR 描述」写好说明再提交。
2. 垫到最新：`git fetch origin && git rebase origin/dev`。冲突只是位置或格式的自己解；要在两种行为之间取舍的（比如别的线程改了同一段逻辑），先读对方的提交说明和它的线程弄清它要什么，把两边的意图都保住；确实只能留一个、而且是产品规则的才停下来问我。
3. 快速检查：按 verify skill 先跑改到部分的快循环（Go 用 `bash .agents/skills/verify/be-check.sh`，前端用「前端快循环」三条，pdnd 跑改到的包），再补本地层表里只有这次改到才要的检查（迁移往返、`-tags dev`、depguardgen、部署脚本测试、改了说明就跑 `bash .github/scripts/docs-check.sh`）。不跑全仓库测试、`-race` 全量、冒烟和 Playwright，那些交给 dev 上的 CI。红了就修，修完重跑红的那一项。
4. 面板改动先按 verify skill「合入前的真环境验收」留证。普通改动不审。承重任务按 reviewing-changes skill「选哪种」先去重，已有报告就复用，未审的整批审一轮。按「收回报告」核实、修复并测试后再合入。
5. 合进 dev：`git push origin HEAD:dev`（普通推送）。被拒说明 dev 又往前走了，回到第 2 步，rebase 后只重跑受冲突影响的检查。不用 `--force`，不碰 main。改动大、几个线程同时碰同一块代码、或关键检查本地跑不了的，先推工作分支、`gh pr create --base dev --draft`，PR 描述末尾单独一行 `Amp-Thread-ID: <本线程链接>`，等 PR 上的 CI 全绿再按本步推 dev。
6. 跟 CI：推完当场按 verify skill「远端层」订阅 dev 头提交的 CI，按「合进 dev 之后」逐提交登记 follow。红了按 ci-triage skill 查，是这次改动引起的就往前加提交修，再推、再订阅；不回退 dev 的历史。
7. CI 绿后按 verify skill「合进 dev 之后」处理发版开关，并立即查自己的面板提交。未上线用本线程一次性日程跟，已上线只读验收，节点独立。不等升级消息，不阻塞下一版。

停下来问我的情况：第 2 步里只能留一个的产品规则冲突、审查发现的致命问题要改产品规则才能修。gitleaks 命中照根 AGENTS.md「红线：仓库公开」自己处理（把值换成占位符再提交，不绕过钩子）；真实密钥已经推到远端的，马上告诉我去换。别的照做，不用问。

发版不在这里：dev 绿了以后，release skill 的定时任务会自动把它发进 main 和 Release，再自动升级生产、升完通知我；出事由升级脚本自动回滚；带不在事务里的迁移、又没登记专项验证的版本不上线（release skill）。

做完告诉我：推进 dev 的提交（带链接）、检查与真环境证据、有没有审查（调了 oracle，或退回的审查线程链接）和结论、CI 结果。CI 还没出结论时先报前三样，之后在原线程补上线、业务核验结论和未完项的下一步。
