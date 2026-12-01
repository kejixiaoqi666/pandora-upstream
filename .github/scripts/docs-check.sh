#!/usr/bin/env bash
# 说明体检（W1，2026-12-01）：说明文件里写到的东西必须还在。扫已跟踪的 AGENTS.md（任意目录）、
# .agents/rules/*.md、.agents/skills/**/*.md，查四样，任一不过就失败并列出「文件:行」：
#   1 规则文件头的 globs：每个规则都要有，每条都要匹配到至少一个已跟踪的文件（git 的 :(glob) 语义）。
#   2 路径：行内代码（`…`）与代码块里像路径的词——以仓库顶层目录或文件开头的（panel/…、.agents/…），
#     或带常见扩展名的相对路径（service/foo.go），或单独的文件名（module-order.md、customer_csp.go）——
#     要能在仓库里找到：从仓库根、从说明所在目录，或作为某个已跟踪路径的结尾。
#     带占位符（<…>、*、$、{…} 以外的花括号展开）、绝对路径、URL、被 .gitignore 忽略的运行时文件不查。
#   3 命令：`make <目标>` 要在某个已跟踪的 Makefile 里有这个目标；`npm run <脚本>` 要在某个已跟踪的
#     package.json 的 scripts 里。
#   4 「<名> skill」要是 .agents/skills/ 下的目录，或下面 GLOBAL_SKILLS 里登记的全局 skill。
# 确实要写一个仓库里没有的路径（讲已删的东西、上游仓库里的文件），加进下面 ALLOW 并写明原因。
# 用法：bash .github/scripts/docs-check.sh（在仓库任意目录跑都行）。契约用例：docs-check_test.sh。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

exec python3 -I - <<'PY'
import json, os, re, subprocess, sys

# 放行：(说明文件，整段匹配的正则；词，原样比较)
ALLOW = [
    # 讲已删的 Docker 装法，提醒不要加回来
    (r"\.agents/rules/deploy-scripts\.md", "panel/deploy/docker"),
    (r"\.agents/rules/deploy-scripts\.md", "panel-docker.yml"),
    # 讲已删的兼容层，提醒不要恢复
    (r"pdnd/AGENTS\.md", "runtime_compat.go"),
    # 上游 sing-box 仓库里的文件
    (r"\.agents/skills/deps-upgrade/SKILL\.md", "transport/v2rayhttp/force_close.go"),
    # gh attestation 的 --signer-workflow 参数（<owner>/<repo>/<路径>）
    (r"\.agents/skills/release/SKILL\.md", "shiheishan/pandora/.github/workflows/release.yml"),
    # 跑过 P4b 分支程序的开发库，迁移账表里记着的改号前的文件名
    (r"\.agents/rules/panel-migrations\.md", "00179_purge_fill_gaps.sql"),
    (r"\.agents/rules/panel-migrations\.md", "00200_purge_route_audit.sql"),
    # Playwright 失败时生成在产物里的文件
    (r"\.agents/rules/frontend-browser-e2e\.md|\.agents/skills/ci-triage/SKILL\.md", "error-context.md"),
]
# 不在本仓库、由 Amp 或用户提供的 skill
GLOBAL_SKILLS = {
    "using-agent-browser", "building-skills", "building-schedules", "creating-artifacts",
    "engineering-rigorously", "assessing-blast-radius", "interrogating-changes", "tracing-decisions",
    "finding-design-resources", "using-motion-plus",
}
# 以这些扩展名结尾的才当路径查（单独的文件名只查第二组：运行时的 config.json 之类不查）
EXTS = (".go", ".ts", ".tsx", ".js", ".mjs", ".css", ".sql", ".sh", ".md", ".json", ".yml", ".yaml",
        ".py", ".proto", ".toml", ".mod", ".sum")
BARE_EXTS = (".go", ".ts", ".tsx", ".js", ".mjs", ".sql", ".sh", ".md", ".yml", ".yaml", ".py", ".proto")


def git(*args):
    return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout


# 按工作区算：已跟踪的加上还没 add 的新文件（不含被忽略的），减去工作区里已经删掉的
tracked = sorted(set(git("ls-files", "-z", "--cached", "--others", "--exclude-standard").split("\0")[:-1])
                 - set(git("ls-files", "-z", "--deleted").split("\0")[:-1]))
paths = set(tracked)
for t in tracked:
    d = os.path.dirname(t)
    while d and d not in paths:
        paths.add(d)
        d = os.path.dirname(d)
suffixes = set()
for p in paths:
    parts = p.split("/")
    for i in range(len(parts)):
        suffixes.add("/".join(parts[i:]))
top = {t.split("/")[0] for t in tracked}
skills = {p.split("/")[2] for p in tracked if p.startswith(".agents/skills/") and p.count("/") >= 3}

make_targets = set()
npm_scripts = set()
for t in tracked:
    base = os.path.basename(t)
    if base in ("Makefile", "GNUmakefile"):
        with open(t, encoding="utf-8", errors="replace") as fh:
            for line in fh:
                m = re.match(r"^([A-Za-z0-9_.-]+)\s*:(?!=)", line)
                if m:
                    make_targets.add(m.group(1))
    elif base == "package.json" and "/node_modules/" not in "/" + t:
        try:
            with open(t, encoding="utf-8") as fh:
                npm_scripts.update((json.load(fh).get("scripts") or {}).keys())
        except (OSError, ValueError):
            pass

docs = sorted(t for t in tracked if
              os.path.basename(t) == "AGENTS.md"
              or re.fullmatch(r"\.agents/rules/[^/]+\.md", t)
              or (t.startswith(".agents/skills/") and t.endswith(".md")))
rules = [t for t in docs if t.startswith(".agents/rules/")]

problems = []


def report(f, line, msg):
    problems.append(f"{f}:{line}: {msg}")


# 1 globs
for r in rules:
    with open(r, encoding="utf-8") as fh:
        lines = fh.read().split("\n")
    if not lines or lines[0] != "---" or "---" not in lines[1:]:
        report(r, 1, "规则文件头缺少 --- 包起来的 globs")
        continue
    end = lines.index("---", 1)
    globs = []
    for i, line in enumerate(lines[1:end], 2):
        m = re.fullmatch(r'\s+-\s+"([^"]+)"\s*', line) or re.fullmatch(r"\s+-\s+'?([^'\s]+)'?\s*", line)
        if m:
            globs.append((i, m.group(1)))
    if not globs:
        report(r, 1, "规则文件头没有 globs")
    for i, g in globs:
        hit = subprocess.run(["git", "ls-files", "--", f":(glob){g}"], check=True, capture_output=True, text=True).stdout
        if not hit:
            report(r, i, f"globs 里的 {g} 匹配不到任何已跟踪的文件")


# 2 路径 / 3 命令 / 4 skill
def expand(word):
    m = re.search(r"\{([^{}\s]*,[^{}\s]*)\}", word)
    if not m:
        return [word]
    out = []
    for alt in m.group(1).split(","):
        out.extend(expand(word[:m.start()] + alt + word[m.end():]))
    return out


def ignored(cands):
    # 退出码 0：至少一个被忽略；1：都没被忽略；别的是出错，不能当成没被忽略放过去
    res = subprocess.run(["git", "check-ignore", "--no-index", "--", *cands], capture_output=True, text=True)
    if res.returncode not in (0, 1):
        sys.exit(f"docs-check: git check-ignore 出错：{res.stderr.strip()}")
    return res.returncode == 0


def check_word(f, n, raw):
    w = raw.split("#", 1)[0]
    w = re.sub(r":\d+(-\d+)?$", "", w).rstrip(":.,/")
    if w.startswith("./"):
        w = w[2:]
    if not w or w.startswith(("/", "+", "../", "-")) or "://" in w or re.search(r"[<>*$|?@\[\]~{}`\\]", w):
        return
    w = re.sub(r"\.[A-Z]\w*$", "", w)  # Go 的限定名：nodeapi/defrules.KeyID 查 nodeapi/defrules
    first = w.split("/")[0]
    if "/" in w:
        if first not in top and not w.endswith(EXTS):
            return  # 接口路由、import 路径之类
    elif not (w.endswith(BARE_EXTS) and re.fullmatch(r"[A-Za-z0-9][\w.-]*", w)):
        return
    rel = os.path.normpath(os.path.join(os.path.dirname(f), w))
    if w in paths or rel in paths or w in suffixes:
        return
    if any(re.fullmatch(pf, f) and w == tok for pf, tok in ALLOW):
        return
    bases = ["", os.path.dirname(f), "panel", "panel/frontend", "pdnd"]
    if ignored([os.path.normpath(os.path.join(b, w)) for b in bases]):
        return
    report(f, n, f"找不到 {w}")


def check_commands(f, n, text):
    for m in re.finditer(r"(?:^|&&|\|\||;|\(|\bthen)\s*make\s+([^;&|)]*)", text):
        args = m.group(1).split()
        i = 0
        while i < len(args) and args[i].startswith("-"):
            i += 2 if args[i] in ("-C", "-f") else 1
        targets = [a for a in args[i:] if "=" not in a]
        if targets and re.fullmatch(r"[A-Za-z0-9_.-]+", targets[0]) and targets[0] not in make_targets:
            report(f, n, f"Makefile 里没有目标 {targets[0]}（make {targets[0]}）")
    for m in re.finditer(r"\bnpm run\s+([A-Za-z0-9:_.-]+)", text):
        if m.group(1) not in npm_scripts:
            report(f, n, f"package.json 里没有脚本 {m.group(1)}（npm run {m.group(1)}）")


for f in docs:
    with open(f, encoding="utf-8") as fh:
        lines = fh.read().split("\n")
    fence = False
    for n, line in enumerate(lines, 1):
        if line.lstrip().startswith("```"):
            fence = not fence
            continue
        chunks = [line] if fence else re.findall(r"`([^`\n]+)`", line)
        for chunk in chunks:
            check_commands(f, n, chunk)
            for text in expand(chunk):
                for w in re.split(r"[\s\"'(),=;]+", text):
                    check_word(f, n, w)
        if not fence:
            for m in re.finditer(r"(?<![\w-])([a-z][a-z0-9-]+) skill\b", line):
                name = m.group(1)
                if name not in skills and name not in GLOBAL_SKILLS:
                    report(f, n, f"没有叫 {name} 的 skill（仓库 .agents/skills/ 或登记的全局 skill）")

if problems:
    print("说明里写到的东西在仓库里找不到：改说明，或把东西放回去。", file=sys.stderr)
    print("确实要写仓库里没有的路径的，加进 .github/scripts/docs-check.sh 的 ALLOW 并写明原因。", file=sys.stderr)
    print("\n".join(problems), file=sys.stderr)
    sys.exit(1)
print(f"docs-check: ok（{len(docs)} 份说明，{len(rules)} 份规则）")
PY
