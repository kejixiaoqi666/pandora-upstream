---
name: release
description: pandora 发版：把 main 快进到 dev 上已全绿的提交、在 main 上打 v* 标签触发 release.yml、看 workflow 出包与来源证明、核对 Release 附件、用 get.sh 实装验收，以及发错了怎么办。用户说「发版」「发个 Release」「打 tag」「出一个版本」「v2026.x」，或要演练发布流程、检查发布包、验证 get.sh 一条命令安装时使用。推 main、打标签、发 Release 每一步都要先问用户。
---

# 发版

发布链路：`dev` 上全绿的提交 → `main` 快进到它 → 推 `v*` 标签 → `.github/workflows/release.yml` 先过绿灯闸，再构建 amd64 / arm64 两份包、出来源证明、建 Release → 部署者用 Release 里的 `get.sh` 一条命令首装或升级。部署者看的说明在 README「部署」一节，这里是维护者的步骤。

**推 `main`、推标签、建或删 Release 都对外可见，每一步做之前先问用户，拿到明确同意再做。** 同意只管那一步，不延伸到下一步。工作分支与 `dev` 上的操作不用问，`dev`、`main` 都不强制推送（根 `AGENTS.md`「仓库约定」）。

## 1. 发版前

- 选要发的提交：测试都在 `dev` 上跑完（12-04 定），`main` 只是指向「已发布的那个绿提交」的指针，推 `main` 只跑 gitleaks。要发的是 `dev` 上某次推送的头提交，它在 `dev` 上触发的 workflow 全部跑完、全绿（verify skill）；动了 `pdnd/`、`nodeapi/`、`proto/` 的推送还跑了 ARM64 race（`Native ARM64` 开头的 job）。`dev` 最新的提交还没绿或是红的，就发之前那个绿提交，不用等：
  ```bash
  git fetch origin
  sha=$(git rev-parse origin/dev)     # 或 dev 上更早的某个全绿提交
  gh run list --commit "$sha" --event push --json workflowName,status,conclusion,headBranch
  ```
  要发的提交必须是某次 dev 推送的头（一次推了几个提交时，中间的提交没被 CI 单独测过）。不要在 `main` 上重跑 pandora-native.yml，也不用再手动触发 ARM64：`release.yml` 的绿灯闸（`.github/scripts/release-gate.sh`）会核从上一个已发布 Release 到这个提交之间 dev 的 CI（各 workflow 最近一次都绿，后来只改文档的推送盖不掉前面的红灯），以及有一次覆盖它节点端代码的成功 ARM64 race（push 或手动触发，节点端代码与标签提交逐字相同）。闸不过就停在 preflight，不签名、不出包。`dev` 上那次推送的 ARM64 因故没跑（如手工取消），用 `gh workflow run pandora-native.yml --ref dev` 补一次。
- 改了热路径的话，改前改后已比过：`perf-compare.yml` 手动触发（基线取上一个标签，Go 基准与两套闸门的本机方式，用法见 `panel/tests/perf/gate/README.md`、`pdnd/tests/perf/gate/README.md`），在 GitHub runner 上跑，不需要测试机；没比或无定论就在给用户的发版说明里写明。多机的绝对容量与真网络下的表现没有自备机器就测不了，发版说明里照写；认证、钱、迁移、节点通道的改动审查过（pre-merge-review skill）。
- 定版本号：三段数字。已发的版本按日期取号（`v2026.10.17`、`v2026.10.23`），同一天再发就把末段加一；预发布加连字符后缀（如 `v2026.12.1-rc.1`，会发成 prerelease）。标签必须匹配 `^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`，否则 workflow 拒绝。同一个版本号不重发（见第 6 节）。
- 演练（可选）：`gh workflow run release.yml --ref <分支> -f version=v0.0.0-dryrun`，只构建、上传 artifact，不建 Release。改过 `release.yml`、`build-release.sh`、`get.sh` 的话先演练一次。
- 汇总要发的内容：自上个标签以来的提交（`git log --oneline <上个标签>.."$sha"`），供 Release 说明与给用户确认用。
- DB-IP 钉的月份：`grep '^DBIP_MONTH=' panel/deploy/update-geoip.sh` 不能早于发版月的上一个月（下载站只留两个月），否则 `build-release.sh` 拒绝出包。要换钉先换（RUNBOOK 第 20 章「换钉」），这条改动和别的一样走工作分支 → `dev` → `main`。
- 这一版生产上要不要走 install：只有 `install.sh` 才装的文件变了，`upgrade.sh` 会拒绝、要用 `deploy.sh install`（没有观察窗口、不自动回滚）。发版前先看：
  ```bash
  git diff --stat <上个标签>.."$sha" -- panel/deploy/systemd panel/deploy/install.sh panel/deploy/install-lib.sh \
    panel/deploy/platform.sh panel/deploy/public-base-url.sh panel/deploy/nginx-pandora.conf panel/deploy/render-nginx.sh \
    panel/deploy/postgresql-pandora.conf panel/deploy/logrotate-pandora
  git diff <上个标签>.."$sha" -- panel/deploy/build-release.sh | grep -E '^[-+]GEOIP_V[46]_'   # ip2region 换了钉
  ```
  这份清单与 `upgrade.sh` 的 `INSTALL_OWNED_RE` 同步。有输出就在给用户的发版说明里写明「这一版生产上走 install，没有自动回滚」；面板机上没有安装记录（`deploy.sh status`）时同样走 install。

## 2. main 快进到这个提交（先问用户）

```bash
git fetch origin
git merge-base --is-ancestor origin/main "${sha:?}" && echo 能快进   # 不能快进就停下，见下
git push origin "${sha:?}":refs/heads/main
```

- 只快进，不做合并提交：`main` 与 `dev` 是同一个提交，`dev` 上的 CI 结果原样复用，推 `main` 只跑秒级的 gitleaks。不要再 `git merge --no-ff dev`：合并提交是 `dev` 上没跑过 CI 的新提交。
- 不能快进说明有人直接往 `main` 提交过：先把 `main` 合回 `dev`（在工作分支上合、推 `dev`、等 `dev` 全绿），再从新的绿提交发。规则集 `protect-main-dev` 也会拒掉非快进的推送。
- 推完 `main` 看到 gitleaks 的 run 出现（几秒）就可以打标签，不用等它跑完：绿灯闸会等没跑完的 run（最多 20 分钟）。

## 3. 打标签（先问用户）

```bash
git tag -a <版本> -m "<版本>" "${sha:?}"
git push origin <版本>
```

- 标签打在 `main` 已推送的提交上（就是上面的 `$sha`）；不在 `main` 上的提交，workflow 会拒绝发布。
- 推完看 preflight 的「The tagged commit must be green on dev」一步：它列出这个提交上每个 workflow 的结论与 ARM64 覆盖用的是哪次 run。
- 用附注标签（`-a`），不要轻量标签。

## 4. 看 workflow 与核对附件

```bash
gh run list --workflow release.yml --limit 3
gh run watch <run-id> --exit-status
gh release view <版本>
```

核对：

- 附件齐全：两个架构的 `pandora-panel_<版本>_linux_<arch>.tar.gz`，各自的 `.sha256` 与 `.manifest.sha256`，`SHA256SUMS`，`get.sh`。包里的 `deploy/MIGRATE-MANIFEST` 是迁移清单（与 `bin/pandora migrate manifest` 逐字相同，安装时核）：`pandora migrate` 按库里的账表核已执行的迁移（RUNBOOK 第 23 章），已发布的迁移文件不能改，改了生产升级会被拒。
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
- 看 `systemctl status pandora-serve pandora-worker`、`pandora migrate status`、用户端与后台能打开、节点一键安装能接入。
- 有上一个版本时再验升级：先装旧版本，再跑新版本的 `get.sh`，确认迁移跑完、数据还在。

机器上只用虚构数据；IP、后台前缀、口令不写进仓库、提交说明与 artifact。

## 6. 发错了怎么办

- **绿灯闸没过**：闸只读结论、不改东西。等没跑完的 workflow 跑完、或补跑 ARM64 后，在同一个 run 上 Re-run failed jobs，不用重打标签。闸指出某个 workflow 是红的，按下一条处理。
- **偶发失败**（runner、网络、GitHub 502）：在同一个 run 上 Re-run failed jobs，不用重打标签。
- **workflow 失败、Release 没建出来，要改代码**：在 `dev` 上往前修（工作分支 → `dev`），等 `dev` 全绿，`main` 快进到新的绿提交（先问用户），删掉远端标签按同一个版本号重打在新提交上（`git push origin :refs/tags/<版本>`，先问用户）。同一个版本号可以重打，因为还没有人拿到过它；只重跑 `release.yml`，不用整套重来。
- **Release 已建出来但包有问题**：不覆盖附件、不重用版本号（部署者可能已经装了，`get.sh` 遇到同版本目录内容不同会停下）。发一个新的补丁版本；问题严重时把坏版本改成 prerelease 或删掉（先问用户），并在新版本说明里写明。
- **部署者要回退**：`get.sh` 不能用来回退到旧版本（新迁移已经跑过，旧二进制的 goose 遇到不认识的更高号迁移不报错，会跑在新 schema 上）。要先用现在装着的程序 `pandora migrate down` 逐个退到旧版本的最高号，再装旧版本的包；`upgrade.sh install <旧版本>`（prod-ops 的 `deploy.sh install`）按这个顺序做，见 `panel/deploy/RUNBOOK.md` 第 21 章。回到旧版只用 `upgrade.sh install`，不要直接跑旧发布包的 `install.sh` 或 `get.sh`，否则迁移不会先退，P4 之前的版本也不碰安装记录，版本记录会停在新版。

## 仓库设置（在本仓库以外，交给用户）

审查建议用户在 GitHub 仓库设置里打开：

- **Immutable releases**：发布后附件与标签不能再改，README 里「核过的就是装的那份」才真正成立。
- **Rulesets**：限制谁能创建 `v*` 标签。

这些是仓库设置，不在代码里；没开之前，在给用户的发版说明里提醒一次。
