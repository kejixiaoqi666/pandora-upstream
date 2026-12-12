#!/usr/bin/env bash
# 说明体检（W1，2026-12-01）：说明文件里写到的东西必须还在。扫已跟踪的 AGENTS.md（任意目录）、
# .agents/rules/*.md、.agents/skills/**/*.md，查四样，任一不过就失败并列出「文件:行」：
#   1 规则文件头的 globs：每个规则都要有，每条都要匹配到至少一个已跟踪的文件。按 Amp 加载规则的语义匹配：
#     不以 ./ 或 ../ 开头的前面隐含 **/（panel/** 也匹配 pdnd/panel/x）；以 ./ 或 ../ 开头的相对于规则文件；
#     拿去比的是文件路径，所以只写目录（不带 /**）的匹配不到东西。支持 * ? ** [...] {a,b}，块列表与
#     ["…"] 两种写法，引号可有可无，行尾可带 # 注释。
#   2 路径：行内代码（`…`）与代码块里像路径的词——以仓库顶层目录或文件开头的（panel/…、.agents/…），
#     或带常见扩展名的相对路径（service/foo.go），或单独的文件名（module-order.md、customer_csp.go）——
#     要能在仓库里找到：从仓库根、从说明所在目录，或作为某个已跟踪路径的结尾。
#     带占位符（<…>、*、$、{…} 以外的花括号展开）、绝对路径、URL、被 .gitignore 忽略的运行时文件不查。
#   3 命令：`make <目标>` 要在某个已跟踪的 Makefile 里有这个目标；`npm run <脚本>` 要在某个已跟踪的
#     package.json 的 scripts 里。
#   4 「<名> skill」要是 .agents/skills/ 下的目录，或下面 GLOBAL_SKILLS 里登记的全局 skill。
#   5 已跟踪的全部 .md：连生产的代码块（ssh prod、bash …/prod-ops/<脚本>.sh）第一行是防误执行头
#     「exit 1  # 示例，勿执行：…」，块里至多一个 heredoc 且它结束在块的最后一行；行内代码里不写 `ssh prod '…'`。
#     RUNBOOK 里会改状态的本机命令块同样要头（按写法认，sql 块的头是「\quit  -- 示例，勿执行：…」），只读块不要。
# 确实要写一个仓库里没有的路径（讲已删的东西、上游仓库里的文件），加进下面 ALLOW 并写明原因。
# 已知查不到的（要靠评审）：反引号和代码块以外的路径与 Markdown 链接；不以顶层目录开头、又不带扩展名的
# 相对目录（service/）；按结尾匹配偏宽，别处另有同样结尾的文件时，挪走被引用的那个不报（service/service.go），
# 所以样板之类要人照着找的路径写完整路径；skill 名只查「<名> skill」紧挨着写、前面不是英文单词的。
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
    # git show 的 <分支>:<路径>：发版运行取 origin/dev 上的 release.sh，不用自己检出的那份
    (r"\.agents/skills/(release|verify|pr-intake)/SKILL\.md", "origin/dev:.agents/skills/release/release.sh"),
    # pr-intake 在 pandora-pr 里取 origin/dev 上的合并脚本（工作区可能是旧的）
    (r"\.agents/skills/pr-intake/SKILL\.md", "origin/dev:.agents/skills/pr-intake/pr-merge.sh"),
    # 上线核验取 origin/dev 上的核验方法匹配脚本
    (r"\.agents/skills/verify/SKILL\.md", "origin/dev:.agents/skills/verify/verify-release.sh"),
    # 跑过 P4b 分支程序的开发库，迁移账表里记着的改号前的文件名
    (r"\.agents/rules/panel-migrations\.md", "00179_purge_fill_gaps.sql"),
    (r"\.agents/rules/panel-migrations\.md", "00200_purge_route_audit.sql"),
    # Y1 改号前的开发库，账表里记着的 00209 的旧文件名（现在是 00211）
    (r"\.agents/rules/panel-migrations\.md", "00209_retention_keep_traffic_reports.sql"),
    # Playwright 失败时生成在产物里的文件
    (r"\.agents/rules/frontend-browser-e2e\.md|\.agents/skills/ci-triage/SKILL\.md", "error-context.md"),
]
# 不在本仓库、由 Amp 或用户提供的 skill
GLOBAL_SKILLS = {
    "using-agent-browser", "building-skills", "building-schedules", "creating-artifacts",
    "engineering-rigorously", "tracing-decisions",
    "finding-design-resources", "using-motion-plus",
}
# 以这些扩展名结尾的才当路径查（单独的文件名只查第二组：运行时的 config.json 之类不查）
EXTS = (".go", ".ts", ".tsx", ".js", ".mjs", ".css", ".sql", ".sh", ".md", ".json", ".yml", ".yaml",
        ".py", ".proto", ".toml", ".mod", ".sum")
BARE_EXTS = (".go", ".ts", ".tsx", ".js", ".mjs", ".sql", ".sh", ".md", ".yml", ".yaml", ".py", ".proto")


def git(*args):
    # 非 UTF-8 的文件名不崩：原样留着，比不上就是找不到
    return subprocess.run(["git", *args], check=True, capture_output=True,
                          encoding="utf-8", errors="surrogateescape").stdout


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
                # 规则行：「目标…:」，可以一行多个目标；排除 := ::= 赋值
                m = re.match(r"^([A-Za-z0-9_.%/-][A-Za-z0-9_.%/ \t-]*?)\s*::?(?!=)", line)
                if m:
                    make_targets.update(m.group(1).split())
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
def glob_re(g):
    """把一条 glob 翻成正则（Amp 的写法：* 不跨目录，** 跨目录，**/ 可以是零层）。"""
    out, i = "", 0
    while i < len(g):
        if g.startswith("**/", i):
            out, i = out + "(?:[^/]*/)*", i + 3
        elif g.startswith("**", i):
            out, i = out + ".*", i + 2
        elif g[i] == "*":
            out, i = out + "[^/]*", i + 1
        elif g[i] == "?":
            out, i = out + "[^/]", i + 1
        elif g[i] == "[" and "]" in g[i + 2:]:
            j = g.index("]", i + 2)
            cls = g[i + 1:j]
            out, i = out + "[" + ("^" + cls[1:] if cls.startswith("!") else cls) + "]", j + 1
        elif g[i] == "{" and "}" in g[i:] and "," in g[i:g.index("}", i)]:
            j = g.index("}", i)
            out, i = out + "(?:" + "|".join(glob_re(a) for a in g[i + 1:j].split(",")) + ")", j + 1
        else:
            out, i = out + re.escape(g[i]), i + 1
    return out


def parse_globs(lines, end):
    """frontmatter 里的 globs：块列表（- "x"、- 'x'、- x，可带 # 注释）或 globs: ["x", 'y']。返回 [(行号, glob 或 None：看不懂的列表项)]。"""
    item = r"""\s*(?:"([^"]*)"|'([^']*)'|([^\s#,\[\]"']+))"""
    globs, in_list = [], False
    for n, line in enumerate(lines[1:end], 2):
        m = re.match(r"globs:\s*(.*?)\s*$", line)
        if m:
            rest = m.group(1)
            if rest.startswith("["):
                for q in re.finditer(item, rest[1:rest.find("]") if "]" in rest else None]):
                    globs.append((n, next(v for v in q.groups() if v is not None)))
            elif rest and not rest.startswith("#"):
                q = re.match(item, rest)
                globs.append((n, next(v for v in q.groups() if v is not None)))
            in_list = not rest or rest.startswith("#")
            continue
        if in_list:
            q = re.match(r"""\s+-\s*(?:"([^"]*)"|'([^']*)'|([^\s#"']+))\s*(?:#.*)?$""", line)
            if q:
                globs.append((n, next(v for v in q.groups() if v is not None)))
            elif re.match(r"\s+-", line):
                globs.append((n, None))  # 列表项写得看不懂
            elif line.strip() and not line.lstrip().startswith("#"):
                in_list = False
    return globs


for r in rules:
    with open(r, encoding="utf-8") as fh:
        lines = fh.read().split("\n")
    if not lines or lines[0] != "---" or "---" not in lines[1:]:
        report(r, 1, "规则文件头缺少 --- 包起来的 globs")
        continue
    globs = parse_globs(lines, lines.index("---", 1))
    if not globs:
        report(r, 1, "规则文件头没有 globs")
    for n, g in globs:
        if g is None:
            report(r, n, "globs 的这一项看不懂（写成 - \"<glob>\"）")
            continue
        if g.startswith(("./", "../")):
            base = os.path.normpath(os.path.join(os.path.dirname(r), g))
            if base == ".." or base.startswith("../"):
                report(r, n, f"globs 里的 {g} 指到了仓库外面")
                continue
            pat = re.compile(glob_re(base))
        else:
            pat = re.compile("(?:[^/]*/)*" + glob_re(g))
        if not any(pat.fullmatch(t) for t in tracked):
            report(r, n, f"globs 里的 {g} 匹配不到任何已跟踪的文件")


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
    res = subprocess.run(["git", "check-ignore", "--no-index", "--", *cands], capture_output=True,
                         encoding="utf-8", errors="surrogateescape")
    if res.returncode not in (0, 1):
        sys.exit(f"docs-check: git check-ignore 出错：{res.stderr.strip()}")
    return res.returncode == 0


def check_word(f, n, raw):
    w = raw.split("#", 1)[0]
    w = re.sub(r":\d+(-\d+)?$", "", w).rstrip(":.,/：，、。；")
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
    if w in suffixes:  # 含从根写的完整路径与相对说明所在目录的路径（它们都是某个已跟踪路径的结尾）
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
            # 带单独参数的选项跳两格；-j、-l 的参数可省，后面是数字才算它的
            takes = args[i] in ("-C", "-f", "-I", "-o", "-W", "--directory", "--file", "--makefile")
            num = args[i] in ("-j", "-l") and i + 1 < len(args) and args[i + 1].isdigit()
            i += 2 if takes or num else 1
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
                for w in re.split(r"[\s\"'(),=;：，、（）；。「」『』]+", text):
                    check_word(f, n, w)
        if not fence:
            for m in re.finditer(r"(?<![\w-])([a-z][a-z0-9-]+) skill\b", line):
                name = m.group(1)
                # 前面紧挨着英文单词的（this skill、an official skill）是英文句子，不是 skill 名
                if re.search(r"[A-Za-z0-9]\s*$", line[:m.start()]):
                    continue
                if name not in skills and name not in GLOBAL_SKILLS:
                    report(f, n, f"没有叫 {name} 的 skill（仓库 .agents/skills/ 或登记的全局 skill）")


# 5 连生产的示例命令（用户 12-01 定）：已跟踪的全部 .md 里，写着 ssh prod 或 bash …/prod-ops/<脚本>.sh 的代码块，
#   第一行必须是防误执行头 GUARD（整块被当成脚本跑时在第一行就退出）；块里有 heredoc 的，只能有一个，且它的结束行
#   是块的最后一行（12-01 事故：外层 heredoc 被说明里的 EOF 提前截断，后面的命令在 orb 里照跑了；头只拦得住下一个块的
#   开头，拦不住同一块里剩下的行）。``` 与 ~~~ 围起来的块、缩进代码块（列表里带缩进的也算）一样查。
#   连生产的写法（PROD）：ssh 加 prod（ssh 可以带 -t、-o … 等选项，prod 可以带 user@）、scp / rsync 到 prod:、
#   prod-ops 的脚本（.agents/skills/prod-ops/<脚本>.sh）。行内代码里出现任何一种都判红，要写就放进带头的代码块；
#   代码块外 $(ssh … prod …) 不管在不在反引号里都判红（12-01 复审的反例：整份说明被外层 heredoc 提前截断后当脚本跑，
#   闭合的 ``` 与说明里的反引号拼成命令替换，行内代码照样执行；$( ) 不要反引号也会执行）。
#   面板机运维手册（HOST_DOCS）里给已登录面板机的人看的本机命令，会改状态的块同样要带头（协调线程 12-01 定）：
#   停起服务、恢复备份、迁移、psql 写、删、挪、换文件、改配置等，按 HOST_WRITE 认；只读的不用。```sql 块的头是
#   SQL_GUARD（psql 读到 \quit 就退出；exit 1 在 psql 里只是一句语法错，后面照跑）。HOST_WRITE 是按写法认的，
#   认不出的写法（新的脚本名、少见的命令）靠评审，加新写法时把它补进 HOST_WRITE
GUARD = "exit 1  # 示例，勿执行"
SQL_GUARD = "\\quit  -- 示例，勿执行"
PROD = re.compile(r"""(?x)
    \bssh\b[^|;&\n]*?(?<![\w@./-])(?:[\w.-]+@)?prod(?![\w./-])
  | \b(?:scp|rsync)\b[^|;&\n]*?(?<![\w@./-])(?:[\w.-]+@)?prod:
  | \bprod-ops/[\w-]+\.sh\b
""")
CODE_SPAN = re.compile(r"(`+)(.+?)(?<!`)\1(?!`)")
SUBST_PROD = re.compile(r"\$\(\s*ssh\b[^)\n]*?(?<![\w@./-])(?:[\w.-]+@)?prod(?![\w./-])")
FENCE = re.compile(r"^(\s*)(`{3,}|~{3,})(.*)$")
HEREDOC = re.compile(r"(?<!<)<<(?!<)-?\s*(['\"]?)([A-Za-z_]\w*)\1")
HOST_DOCS = {"panel/deploy/RUNBOOK.md"}
HOST_WRITE = re.compile(r"""(?x)
    \bsystemctl\s+(?:--\S+\s+)*(?:start|stop|restart|reload|try-restart|reload-or-restart|enable|disable|mask|unmask
                                   |kill|daemon-reload|reset-failed|edit|set-property)\b
  | \bmigrate\s+(?:up|down|redo|reset)\b
  | \b(?:restore-postgres|verify-backup|install|upgrade|bootstrap|get|update-geoip|update-cloudflare-realip)\.sh\b
  | \bedge-tls\.sh\s+(?!status\b)\w
  | \bpandora(?:-as-service)?\s+admin\s+(?!list\b)[\w-]+
  | (?:^|[\s;&|(])(?:sudo\s+)?(?:rm|mv|cp|ln|chown|chmod|chattr|truncate|shred|install|tee|sudoedit|dropdb|createdb
                                 |pg_restore|pg_ctl|pg_ctlcluster|pg_dropcluster|pg_upgradecluster|apt-get|apt|dpkg|ufw
                                 |firewall-cmd|nft|iptables|useradd|userdel|kill|pkill|crontab|certbot)\b
  | \bnginx\s+-s\b | \bsed\s+-i\b
  | \b(?:INSERT|UPDATE|DELETE|ALTER|DROP|TRUNCATE|CREATE|GRANT|REVOKE|REINDEX|VACUUM|CLUSTER)\b
  | \bpg_(?:cancel|terminate)_backend\b
  | (?<![<>&0-9=-])>>?\s*/(?!dev/)
""")


def check_block(f, start, lang, body):
    # 注释行不算；占位符 <…> 先去掉（<面板主机>/9443 里的 > 不是重定向）
    code = [re.sub(r"<[^<>\s][^<>]*>", "X", x) for x in body if not x.lstrip().startswith(("#", "--"))]
    prod = any(PROD.search(x) for x in body)
    if not prod and not (f in HOST_DOCS and any(HOST_WRITE.search(x) for x in code)):
        return
    what = "连生产的代码块" if prod else "会改状态的本机命令块"
    guard = SQL_GUARD if lang == "sql" else GUARD
    if not body or not body[0].lstrip().startswith(guard):
        report(f, start + 1, f"{what}第一行要是防误执行头「{guard}：…」")
    heredocs = [(i, m.group(2)) for i, x in enumerate(body) for m in HEREDOC.finditer(x)]
    if len(heredocs) > 1:
        report(f, start + 1 + heredocs[1][0], f"{what}里只放一个 heredoc：拆成几个块，各带防误执行头")
    elif heredocs:
        i, tag = heredocs[0]
        end = next((j for j in range(i + 1, len(body)) if body[j].strip() == tag), None)
        last = max(j for j, x in enumerate(body) if x.strip())
        if end != last:
            report(f, start + 1 + i, f"heredoc 的结束行 {tag} 要是这个代码块的最后一行：后面的命令挪进下一个带防误执行头的块")


def indented(line):
    return line.startswith(("    ", "\t"))


md = sorted(t for t in tracked if t.endswith(".md") and "/node_modules/" not in "/" + t and os.path.isfile(t))
for f in md:
    with open(f, encoding="utf-8", errors="replace") as fh:
        lines = fh.read().split("\n")
    body, start, lang, fence = None, 0, "", ""
    ind, ind_start, prev_blank = None, 0, True
    for n, line in enumerate(lines, 1):
        if body is not None:
            m = FENCE.match(line)
            # 收尾的围栏：同一种字符，不短于开头那个，后面只有空白
            if m and m.group(2)[0] == fence[0] and len(m.group(2)) >= len(fence) and not m.group(3).strip():
                check_block(f, start, lang, body)
                body = None
            else:
                body.append(line)
            continue
        # 缩进代码块：空行之后起头的一段缩进行（中间的空行算块里的），遇到不缩进的非空行结束
        if ind is not None:
            if indented(line) or not line.strip():
                ind.append(line)
                continue
            while ind and not ind[-1].strip():
                ind.pop()
            check_block(f, ind_start, "", ind)
            ind = None
        m = FENCE.match(line)
        if m and not (m.group(2)[0] == "`" and "`" in m.group(3)):
            body, start, fence = [], n, m.group(2)
            lang = m.group(3).strip().split(" ")[0]
            prev_blank = False
            continue
        if prev_blank and indented(line) and line.strip():
            ind, ind_start = [line], n - 1
            prev_blank = False
            continue
        prev_blank = not line.strip()
        if any(PROD.search(s.group(2)) for s in CODE_SPAN.finditer(line)):
            report(f, n, f"连生产的命令写在了行内代码里：放进第一行是防误执行头「{GUARD}：…」的代码块")
        elif SUBST_PROD.search(line):
            report(f, n, "代码块外写了 $(ssh … prod …)：这一行被当成脚本跑时会执行，放进带防误执行头的代码块")
    if body is not None:
        check_block(f, start, lang, body)
    if ind is not None:
        while ind and not ind[-1].strip():
            ind.pop()
        check_block(f, ind_start, "", ind)

if problems:
    print("说明里写到的东西在仓库里找不到：改说明，或把东西放回去。", file=sys.stderr)
    print("确实要写仓库里没有的路径的，加进 .github/scripts/docs-check.sh 的 ALLOW 并写明原因。", file=sys.stderr)
    print("\n".join(problems), file=sys.stderr)
    sys.exit(1)
print(f"docs-check: ok（{len(docs)} 份说明，{len(rules)} 份规则）")
PY
