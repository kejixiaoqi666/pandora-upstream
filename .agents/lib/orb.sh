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

# dev_compose_args：数据基座的 compose 参数，设到数组 DEV_COMPOSE。orb 里叠 dev/docker-compose.orb.yml
# （fsync=off 等求快、容器随 docker 自启），别的机器不叠：关掉刷盘只适合一次性的 orb。
dev_compose_args() {
  DEV_COMPOSE=(-f dev/docker-compose.yml)
  if is_orb; then DEV_COMPOSE+=(-f dev/docker-compose.orb.yml); fi
  DEV_COMPOSE+=(--env-file dev/.env)
}
