# shellcheck shell=bash
# .agents/setup、.agents/resume 与 .agents/skills/dev-server/ensure-dev-server.sh 共用（source）：
# 判断是不是 Amp orb，以及开发数据基座的 docker compose 参数。工作目录要是 panel/。

# is_orb：是不是 Amp orb。认 AMP_ORB=1（agent 的 shell 与受管服务里都有），再认 orb 才有的 Amp 工作负载启动器
# （amp-run-workload），免得哪种启动方式没带上这个变量。只看有没有 amp 命令不行：本机装了 Amp CLI 也有。
orb_marker=/usr/local/bin/amp-run-workload
is_orb() { [ "${AMP_ORB:-}" = 1 ] || [ -x "$orb_marker" ]; }

# is_ops：是不是运维项目（xiaobai/pandora-ops）的 orb。那个项目设了环境变量 PANDORA_ORB_ROLE=ops：
# 线程只经 SSH 连生产、跑 prod-ops 与 release 的脚本（要 git、ssh、scp、jq、gh、curl，orb 自带），
# 用不到 Go、前端依赖、数据基座与缓存预热。
is_ops() { [ "${PANDORA_ORB_ROLE:-}" = ops ]; }

# plugin_push_hook：xiaobai 个人插件仓库（Amp 克隆在 ~/.cache/amp/repositories/ampcode.com-user-plugins）推送前
# 必过它自带的 check.sh（类型检查与加载自检）。那个仓库的 pre-push 在它的 .githooks/ 里，要 core.hooksPath 指过去才生效；
# 克隆时机由 Amp 定，setup 时可能还没有，所以不改仓库本身，而是在全局 git 配置里按路径条件引入（includeIf），
# 以后什么时候克隆、克隆几份都带上。setup 与 resume 都调：Amp 重写 ~/.gitconfig 时下次睡醒补回。
plugin_push_hook() {
  local inc="$HOME/.config/git/user-plugins.gitconfig" key='includeIf.gitdir:**/ampcode.com-user-plugins/.path'
  mkdir -p "$(dirname "$inc")"
  printf '[core]\n\thooksPath = .githooks\n' >"$inc"
  [ "$(git config --global --get "$key" || true)" = "$inc" ] || git config --global "$key" "$inc"
}

# dev_compose_args：数据基座的 compose 参数，设到数组 DEV_COMPOSE。orb 里叠 dev/docker-compose.orb.yml
# （fsync=off 等求快、容器随 docker 自启），别的机器不叠：关掉刷盘只适合一次性的 orb。
dev_compose_args() {
  DEV_COMPOSE=(-f dev/docker-compose.yml)
  if is_orb; then DEV_COMPOSE+=(-f dev/docker-compose.orb.yml); fi
  DEV_COMPOSE+=(--env-file dev/.env)
}
