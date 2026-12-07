#!/usr/bin/env bash
# frontend_gate.sh — 在隔离临时目录内用本地桩模块替代私有图标包 @hugeicons-pro/core-stroke-rounded，
# 严格锁定其余公开依赖版本，依次执行前端五项全量门禁（typecheck / lint / test / build / audit）。
# 不会改动仓库工作树或提交任何本地桩文件。
#
# 用法：
#   bash panel/tests/agy/frontend_gate.sh [--ref <git-ref> | --target-dir <panel/frontend>] [--log-dir <dir>] [--cache-dir <dir>]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"

REF=""
TARGET_DIR=""
LOG_DIR=""
CACHE_DIR="${PANDORA_NPM_CACHE:-${TMPDIR:-/tmp}/pandora-frontend-npm-cache}"
PRIVATE_PKG="@hugeicons-pro/core-stroke-rounded"
USE_CASE_SENSITIVE_IMG=1

while [[ $# -gt 0 ]]; do
  case "$1" in
    --ref)
      REF="${2:?missing value for --ref}"
      shift 2
      ;;
    --target-dir)
      TARGET_DIR="${2:?missing value for --target-dir}"
      shift 2
      ;;
    --log-dir)
      LOG_DIR="${2:?missing value for --log-dir}"
      shift 2
      ;;
    --cache-dir)
      CACHE_DIR="${2:?missing value for --cache-dir}"
      shift 2
      ;;
    --no-case-sensitive)
      USE_CASE_SENSITIVE_IMG=0
      shift
      ;;
    -h|--help)
      sed -n '2,10p' "$0"
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

if [[ -n "$REF" && -n "$TARGET_DIR" ]]; then
  echo "cannot specify both --ref and --target-dir" >&2
  exit 2
fi

if [[ -z "$LOG_DIR" ]]; then
  LOG_DIR="$(mktemp -d "${TMPDIR:-/tmp}/pandora-fe-gate-logs.XXXXXX")"
else
  mkdir -p "$LOG_DIR"
fi
mkdir -p "$CACHE_DIR"

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/pandora-fe-gate-work.XXXXXX")"
CS_IMG=""
CS_MOUNT=""
cleanup() {
  if [[ -n "$CS_MOUNT" ]]; then
    hdiutil detach "$CS_MOUNT" -force >/dev/null 2>&1 || true
  fi
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

FE_DIR="$WORK_DIR/frontend"
# macOS 默认 APFS 大小写不敏感，上游存在同目录仅大小写不同的文件对（如 RuleGroups.tsx 与 ruleGroups.ts、
# Legacy.tsx 与 legacy.ts）；在 macOS 上自动挂一块临时大小写敏感 APFS 稀疏镜像，使 tsc/knip/vite 行为与 Linux CI 一致。
if [[ "$USE_CASE_SENSITIVE_IMG" -eq 1 && "$(uname -s)" == "Darwin" ]] && command -v hdiutil >/dev/null 2>&1; then
  touch "$WORK_DIR/.cs_probe"
  if [[ -e "$WORK_DIR/.CS_PROBE" ]]; then
    CS_IMG="$WORK_DIR/cs.sparseimage"
    CS_MOUNT="$WORK_DIR/mnt"
    mkdir -p "$CS_MOUNT"
    hdiutil create -quiet -size 4g -type SPARSE -fs "Case-sensitive APFS" -volname "pandora-fe-gate" "$CS_IMG"
    hdiutil attach -quiet -nobrowse -mountpoint "$CS_MOUNT" "$CS_IMG"
    FE_DIR="$CS_MOUNT/frontend"
    echo "[frontend_gate] mounted temporary Case-sensitive APFS workspace (matching Linux CI)"
  fi
  rm -f "$WORK_DIR/.cs_probe"
fi
mkdir -p "$FE_DIR"

if [[ -n "$REF" ]]; then
  echo "[frontend_gate] extracting panel/frontend from git ref: $REF"
  git -C "$REPO_ROOT" archive "$REF" panel/frontend | tar -x --strip-components=2 -C "$FE_DIR"
else
  SRC_DIR="${TARGET_DIR:-$REPO_ROOT/panel/frontend}"
  echo "[frontend_gate] copying frontend from working dir: $SRC_DIR"
  (cd "$SRC_DIR" && tar --exclude='./node_modules' --exclude='./dist' --exclude='./storybook-static' -cf - .) | tar -x -C "$FE_DIR"
fi

# 备份原始 package.json 与 package-lock.json，供后续恢复以保证 knip / 单测看到与仓库一致的文件
cp "$FE_DIR/package.json" "$WORK_DIR/package.json.orig"
cp "$FE_DIR/package-lock.json" "$WORK_DIR/package-lock.json.orig"

# 1. 仅从临时 package.json 与 package-lock.json 剥离私有图标包，锁死其余全部公开包版本
node - "$FE_DIR" "$PRIVATE_PKG" <<'EOF'
const fs = require('node:fs')
const path = require('node:path')

const feDir = process.argv[2]
const privPkg = process.argv[3]

const pkgPath = path.join(feDir, 'package.json')
const lockPath = path.join(feDir, 'package-lock.json')

const pkg = JSON.parse(fs.readFileSync(pkgPath, 'utf8'))
const privVer = pkg.dependencies?.[privPkg] || '0.0.0-stub'
if (pkg.dependencies) delete pkg.dependencies[privPkg]
if (pkg.devDependencies) delete pkg.devDependencies[privPkg]
fs.writeFileSync(pkgPath, JSON.stringify(pkg, null, 2) + '\n')

const lock = JSON.parse(fs.readFileSync(lockPath, 'utf8'))
if (lock.packages?.['']?.dependencies) {
  delete lock.packages[''].dependencies[privPkg]
}
if (lock.packages?.['']?.devDependencies) {
  delete lock.packages[''].devDependencies[privPkg]
}
if (lock.packages) {
  for (const k of Object.keys(lock.packages)) {
    if (k === `node_modules/${privPkg}` || k.endsWith(`/node_modules/${privPkg}`)) {
      delete lock.packages[k]
    }
  }
}
if (lock.dependencies) {
  delete lock.dependencies[privPkg]
}

// 核对剩余锁文件不包含其他非 npmjs 私有源
const nonPublic = []
for (const [k, v] of Object.entries(lock.packages || {})) {
  if (v && typeof v.resolved === 'string' && !v.resolved.startsWith('https://registry.npmjs.org/')) {
    nonPublic.push(`${k} -> ${v.resolved}`)
  }
}
if (nonPublic.length > 0) {
  console.error('unexpected non-npmjs packages in lockfile:', nonPublic)
  process.exit(1)
}

fs.writeFileSync(lockPath, JSON.stringify(lock, null, 2) + '\n')
console.log(`[frontend_gate] stripped ${privPkg}@${privVer} from temp lockfile; all remaining packages pinned to registry.npmjs.org`)
EOF

# 2. 使用官方公开源 + 空 userconfig 安装锁定依赖（不读取宿主机 ~/.npmrc 或任何私有令牌）
echo "[frontend_gate] running npm ci (public registry, locked versions)..."
(
  cd "$FE_DIR"
  npm ci \
    --registry=https://registry.npmjs.org \
    --userconfig=/dev/null \
    --cache="$CACHE_DIR" \
    --no-audit \
    --no-fund \
    --prefer-offline
) > "$LOG_DIR/npm-ci.log" 2>&1

# 3. 趁锁文件与公开生产依赖完全对应先跑 npm audit --omit=dev
echo "[frontend_gate] running npm audit --omit=dev..."
set +e
(
  cd "$FE_DIR"
  npm audit --omit=dev \
    --registry=https://registry.npmjs.org \
    --userconfig=/dev/null \
    --cache="$CACHE_DIR"
) > "$LOG_DIR/audit.log" 2>&1
AUDIT_EC=$?
(
  cd "$FE_DIR"
  npm audit --omit=dev --json \
    --registry=https://registry.npmjs.org \
    --userconfig=/dev/null \
    --cache="$CACHE_DIR"
) > "$LOG_DIR/audit.json" 2>&1
set -e

# 4. 恢复原始 package.json / package-lock.json，并在 node_modules 构造本地桩模块（不进提交）
cp "$WORK_DIR/package.json.orig" "$FE_DIR/package.json"
cp "$WORK_DIR/package-lock.json.orig" "$FE_DIR/package-lock.json"

node - "$FE_DIR" "$PRIVATE_PKG" <<'EOF'
const fs = require('node:fs')
const path = require('node:path')

const feDir = process.argv[2]
const privPkg = process.argv[3]
const pkg = JSON.parse(fs.readFileSync(path.join(feDir, 'package.json'), 'utf8'))
const version = pkg.dependencies?.[privPkg] || '4.3.4'

const names = new Set()
const importRe = /(?:import|export)\s+(?:type\s+)?\{([^{}]*)\}\s*from\s*['"]@hugeicons-pro\/core-stroke-rounded['"]/g

function walk(dir) {
  if (!fs.existsSync(dir)) return
  for (const ent of fs.readdirSync(dir, { withFileTypes: true })) {
    if (ent.name === 'node_modules' || ent.name === 'dist' || ent.name === 'storybook-static') continue
    const full = path.join(dir, ent.name)
    if (ent.isDirectory()) {
      walk(full)
    } else if (/\.(ts|tsx|js|jsx|mjs|cjs|mdx)$/.test(ent.name)) {
      const txt = fs.readFileSync(full, 'utf8')
      for (const m of txt.matchAll(importRe)) {
        const spec = m[1]
          .replace(/\/\*[\s\S]*?\*\//g, '')
          .replace(/\/\/[^\n]*/g, '')
        for (const raw of spec.split(',')) {
          const item = raw.trim().replace(/^type\s+/, '')
          if (!item) continue
          const imported = item.split(/\s+as\s+/)[0].trim()
          if (/^[A-Za-z_$][A-Za-z0-9_$]*$/.test(imported)) {
            names.add(imported)
          }
        }
      }
    }
  }
}

walk(feDir)
const sorted = [...names].sort()
if (sorted.length === 0) {
  console.error('no icon imports found for', privPkg)
  process.exit(1)
}

const stubRoot = path.join(feDir, 'node_modules', ...privPkg.split('/'))
const esmDir = path.join(stubRoot, 'dist', 'esm')
fs.mkdirSync(esmDir, { recursive: true })

// 核对 @hugeicons/react 的类型定义，确保 stub 的 IconSvgElement 形状完全一致
const stubPkg = {
  name: privPkg,
  version,
  type: 'module',
  main: './dist/esm/index.min.js',
  module: './dist/esm/index.min.js',
  types: './dist/esm/index.d.ts',
  exports: {
    '.': {
      types: './dist/esm/index.d.ts',
      import: './dist/esm/index.min.js',
      default: './dist/esm/index.min.js',
    },
  },
}
fs.writeFileSync(path.join(stubRoot, 'package.json'), JSON.stringify(stubPkg, null, 2) + '\n')

// 每个图标导出符合 @hugeicons/react IconSvgElement ([tag, attrs][]) 的空占位图元数据
const jsLines = ['const STUB_ICON = Object.freeze([Object.freeze(["path", Object.freeze({ d: "M0 0" })])]);']
const dtsLines = ['import type { IconSvgElement } from "@hugeicons/react";']
for (const name of sorted) {
  jsLines.push(`export const ${name} = STUB_ICON;`)
  dtsLines.push(`export declare const ${name}: IconSvgElement;`)
}
fs.writeFileSync(path.join(esmDir, 'index.min.js'), jsLines.join('\n') + '\n')
fs.writeFileSync(path.join(esmDir, 'index.d.ts'), dtsLines.join('\n') + '\n')
console.log(`[frontend_gate] generated local stub for ${privPkg}@${version} with ${sorted.length} exported icons`)
EOF

run_step() {
  local name="$1"
  shift
  echo "[frontend_gate] running $name..."
  set +e
  (cd "$FE_DIR" && "$@") > "$LOG_DIR/${name}.log" 2>&1
  local ec=$?
  set -e
  echo "[frontend_gate] $name exit=$ec"
  return $ec
}

TYPECHECK_EC=0
LINT_EC=0
TEST_EC=0
BUILD_EC=0

run_step typecheck npm run typecheck || TYPECHECK_EC=$?
run_step lint npm run lint || LINT_EC=$?
run_step test npm test || TEST_EC=$?
run_step build npm run build || BUILD_EC=$?

# 汇总构建产物大小供记录
{
  echo "=== DIST FILES ==="
  if [[ -d "$FE_DIR/dist" ]]; then
    (cd "$FE_DIR" && find dist -type f | sort | while read -r f; do
      sz=$(wc -c < "$f" | tr -d ' ')
      printf "%10s  %s\n" "$sz" "$f"
    done)
  else
    echo "(no dist directory)"
  fi
} > "$LOG_DIR/dist-sizes.txt"

cat <<SUMMARY | tee "$LOG_DIR/summary.txt"
=== FRONTEND GATE SUMMARY ===
ref=${REF:-working-tree}
typecheck_exit=$TYPECHECK_EC
lint_exit=$LINT_EC
test_exit=$TEST_EC
build_exit=$BUILD_EC
audit_exit=$AUDIT_EC
logs=$LOG_DIR
SUMMARY

if [[ $TYPECHECK_EC -ne 0 || $LINT_EC -ne 0 || $TEST_EC -ne 0 || $BUILD_EC -ne 0 ]]; then
  exit 1
fi
exit 0
