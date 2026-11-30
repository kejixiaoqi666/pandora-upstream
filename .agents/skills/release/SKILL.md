---
name: release
description: pandora 发版：把主线合进 main、在 main 上打 v* 标签触发 release.yml、看 workflow 出包与来源证明、核对 Release 附件、用 get.sh 实装验收，以及发错了怎么办。用户说「发版」「发个 Release」「打 tag」「出一个版本」「v2026.x」，或要演练发布流程、检查发布包、验证 get.sh 一条命令安装时使用。推 main、打标签、发 Release 每一步都要先问用户。
---

# 发版

发布链路：`main` 上的提交 → 推 `v*` 标签 → `.github/workflows/release.yml` 构建 amd64 / arm64 两份包、出来源证明、建 Release → 部署者用 Release 里的 `get.sh` 一条命令首装或升级。部署者看的说明在 README「部署」一节，这里是维护者的步骤。

**推 `main`、推标签、建或删 Release 都对外可见，每一步做之前先问用户，拿到明确同意再做。** 同意只管那一步，不延伸到下一步。

## 1. 发版前

- 主线 CI 全绿：最新主线提交的 GitHub Actions 全绿（verify skill）。
- 改了热路径的话，性能闸门已过（`panel/tests/perf/gate/README.md`、`pdnd/tests/perf/gate/README.md`，要一台专用测试机；没跑就在给用户的发版说明里写明）；认证、钱、迁移、节点通道的改动审查过（pre-merge-review skill）。
- **CoinPayments 发票号临时放行收回**（2026-10-14 起的临时口径，收回前不发版）：文档没写明建单响应的 `invoices[].id` 与回调、回查的 `invoice.id` 是同一个号，`panel/internal/module/payment/service/record.go` 里 CoinPayments 单号不一致时只记日志照常入账。发版前在 CoinPayments 沙箱建几张发票并付掉（至少一笔付成，否则没有样本），在那台面板的库里跑：

  ```sql
  SELECT p.id, i.out_trade_no, i.provider_ref, p.provider_payment_id
  FROM payments p
  JOIN payment_intents i ON i.id = p.payment_intent_id
  JOIN payment_providers pp ON pp.id = p.provider_id
  WHERE pp.adapter = 'coinpayments'
    AND i.provider_ref IS NOT NULL
    AND i.provider_ref <> p.provider_payment_id;
  ```

  - 有样本且 0 行：两个号相同。删掉 `record.go` 里 `AdapterCoinPayments` 的放行分支，把 `TestWebhookProviderRefMismatchCoinPaymentsLogsOnly`（`record_ref_pg_test.go`）改成和 BTCPay 一样拒收并落证据，删掉 `.agents/rules/module-payment.md` 里「临时口径（待沙箱核实）」一段，过 CI 后再发版。
  - 有一行不同：两个号不同。不要删放行分支，改成建单时存回查用的那个号（或入账时按回查结果核对），另开任务做完再发版。
- 定版本号：三段数字。已发的版本按日期取号（`v2026.10.17`、`v2026.10.23`），同一天再发就把末段加一；预发布加连字符后缀（如 `v2026.12.1-rc.1`，会发成 prerelease）。标签必须匹配 `^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`，否则 workflow 拒绝。同一个版本号不重发（见第 6 节）。
- 演练（可选）：`gh workflow run release.yml --ref <分支> -f version=v0.0.0-dryrun`，只构建、上传 artifact，不建 Release。改过 `release.yml`、`build-release.sh`、`get.sh` 的话先演练一次。
- 汇总要发的内容：自上个标签以来的提交（`git log --oneline <上个标签>..main`），供 Release 说明与给用户确认用。

## 2. 合进 main（先问用户）

```bash
git checkout main && git merge --ff-only origin/main && git merge --no-ff dev
git diff --stat dev main   # 应为空：两边树一致
git push origin main
git checkout dev
```

推完等 `main` 上的 CI 结论。

## 3. 打标签（先问用户）

```bash
git tag -a <版本> -m "<版本>" main
git push origin <版本>
```

- 标签打在 `main` 已推送的提交上；不在 `main` 上的提交，workflow 会拒绝发布。
- 用附注标签（`-a`），不要轻量标签。

## 4. 看 workflow 与核对附件

```bash
gh run list --workflow release.yml --limit 3
gh run watch <run-id> --exit-status
gh release view <版本>
```

核对：

- 附件齐全：两个架构的 `pandora-panel_<版本>_linux_<arch>.tar.gz`，各自的 `.sha256` 与 `.manifest.sha256`，`SHA256SUMS`，`get.sh`。
- 来源证明能过（下载到临时目录再核）：
  ```bash
  gh attestation verify pandora-panel_<版本>_linux_amd64.tar.gz --repo shiheishan/pandora \
    --signer-workflow shiheishan/pandora/.github/workflows/release.yml --source-ref refs/tags/<版本>
  ```
- `sha256sum -c SHA256SUMS` 通过。
- 发布说明里的版本号、核对命令正确；预发布标记与版本号一致。

## 5. 实装验收

要一台全新的 Linux 机器，由用户提供（orb 连不到任何服务器，也不拿 orb 当安装目标）。用户没给机器时不做这一步，在发版说明里写明「没有实装验收，安装链路的证据只有 CI 的 `panel-deploy.yml` 与 release workflow」。

有机器时按 README 第 1 节跑一条命令安装：

- 首装：`curl -fsSL https://github.com/shiheishan/pandora/releases/download/<版本>/get.sh | sudo bash`（`latest` 只指向非预发布版本），用虚构域名或 IP 证书走完安装器。
- 看 `systemctl status pandora-serve pandora-worker`、`pandora migrate status`、门户与后台能打开、节点一键安装能接入。
- 有上一个版本时再验升级：先装旧版本，再跑新版本的 `get.sh`，确认迁移跑完、数据还在。

机器上只用虚构数据；IP、后台前缀、口令不写进仓库、提交说明与 artifact。

## 6. 发错了怎么办

- **workflow 失败、Release 没建出来**：修好后删掉远端标签再打（`git push origin :refs/tags/<版本>`，先问用户），同一个版本号可以重打，因为还没有人拿到过它。
- **Release 已建出来但包有问题**：不覆盖附件、不重用版本号（部署者可能已经装了，`get.sh` 遇到同版本目录内容不同会停下）。发一个新的补丁版本；问题严重时把坏版本改成 prerelease 或删掉（先问用户），并在新版本说明里写明。
- **部署者要回退**：`get.sh` 不能用来回退到旧版本（新迁移已经跑过，旧二进制会跑在新 schema 上）。按 `panel/deploy/RUNBOOK.md` 先 `pandora migrate down` 逐个退迁移，再装旧版本的包。

## 仓库设置（在本仓库以外，交给用户）

审查建议用户在 GitHub 仓库设置里打开：

- **Immutable releases**：发布后附件与标签不能再改，README 里「核过的就是装的那份」才真正成立。
- **Rulesets**：限制谁能创建 `v*` 标签。

这些是仓库设置，不在代码里；没开之前，在给用户的发版说明里提醒一次。
