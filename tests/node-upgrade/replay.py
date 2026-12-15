"""离线比较节点健康信号。参数是含 samples/、history.tsv、active 的私有副本。

active 只存当前 round.env 的 STARTED=秒，无轮次时写 STARTED=0。
取样和历史按 prod-ops 只读复制到 .amp/in/orb-backup，不提交、不打印原始行。
仅模拟首步，假定安装完成。没有逐分钟真连、任务摘要、启动错误和面板状态，
所以只比较触发复核的信号，不推断判坏、回退或真实故障率。退出 2 表示覆盖不足，
1 表示有待复核信号，0 也不代替上线验收。
"""

import argparse
from bisect import bisect_left
from collections import Counter, defaultdict
from datetime import datetime
from pathlib import Path
import re
import subprocess
import tempfile
from zoneinfo import ZoneInfo


ROOT = Path(__file__).resolve().parents[2]
WEEK = 7 * 24 * 60


def rules():
    # 只执行仓库正式脚本里的两段纯 awk，不调用 tick 或发布入口。格式变了就停。
    source = (ROOT / '.agents/skills/prod-ops/node-round.sh').read_text()
    base = source.split('recent $((t - 1800)) "$t" | awk -F \'\\t\' \'')[1].split("' >\"$DIR/base$n.tsv\"")[0]
    judge = source.split(' -v ss="$SOFT_STRIKES" \'')[1].split("')\"")[0]
    limits = re.search(r'^MIN_USERS=(\d+) MIN_CONNS=(\d+) HARD_STRIKES=(\d+) SOFT_STRIKES=(\d+)$', source, re.M)
    if not limits or 'print "H\\t"' not in judge or 'mach[id]' not in base:
        raise ValueError('正式判据格式变化')
    return base, judge, dict(zip(('mu', 'mc', 'hs', 'ss'), limits.groups()))


def load(folder):
    busy = []
    for row in (folder / 'history.tsv').read_text().splitlines():
        end, start = map(int, row.split('\t')[:2])
        if not 0 < start <= end:
            raise ValueError('轮次时间无效')
        busy.append((start, end))
    active = re.fullmatch(r'STARTED=(\d+)', (folder / 'active').read_text().strip())
    if not active:
        raise ValueError('缺少进行中轮次状态')
    if int(active[1]):
        busy.append((int(active[1]), float('inf')))
    frames = defaultdict(dict)
    for path in (folder / 'samples').glob('h*.tsv'):
        for line in path.read_text().splitlines():
            fields = line.split('\t')
            t = int(fields[0])
            if (len(fields) not in (7, 8) or not fields[1] or fields[1] in frames[t]
                    or fields[2] not in ('0', '1') or not fields[3].isdigit()
                    or any(not re.fullmatch(r'-|\d+(?:\.\d+)?', x) for x in fields[4:])):
                raise ValueError('样本重复或格式无效')
            frames[t][fields[1]] = line + '\n'
    return frames, busy


def replay(work, frames, times, start, group, programs):
    base, judge, limits = programs
    wave = ''.join(node + '\n' for node in group)
    (work / 'wave1').write_text(wave)
    strikes = work / 'strikes.tsv'
    strikes.write_text('')
    recent = work / 'recent'

    def rows(left, right):
        return ''.join(line for t in times[bisect_left(times, left):right] for line in frames[t].values())

    awk = ['awk', '-F', '\t']
    baseline = subprocess.check_output(awk + [base], input=rows(times[start] - 1800, start + 1), text=True)
    (work / 'base1.tsv').write_text(baseline)
    args = dict(limits, waves=1, dir=work, recent_file=recent, wat=times[start], wdone=times[start])
    for key, value in args.items():
        awk.extend(['-v', f'{key}={value}'])
    checked = ''.join(node + '\t1\n' for node in group)
    for i in range(start + 1, len(times)):
        t = times[i]
        recent.write_text(rows(t - 299, i + 1))
        out = subprocess.check_output(awk + ['-v', f't={t}', judge], input=checked, text=True)
        state, hard, soft = [], set(), set()
        for line in out.splitlines():
            kind, node, reason, *_ = line.split('\t')
            if kind == 'S':
                state.append(line[2:] + '\n')
            elif kind == 'B':
                hard.add(reason.split('（')[0].split(' ')[0])
            elif kind == 'H':
                soft.add('TCP' if reason.startswith('TCP') else '在线用户')
        strikes.write_text(''.join(state))
        # 候选只把软信号降为监控。硬信号仍需复核，不能凭样本认定版本故障。
        yield t, bool(hard or soft), bool(hard), hard | soft


def stamp(t):
    return datetime.fromtimestamp(t, ZoneInfo('Asia/Shanghai')).strftime('%m-%d %H:%M:%S')


def compare(folder):
    frames, busy = load(folder)
    if not frames:
        print('无样本')
        return 2
    times = sorted(frames)
    times = times[bisect_left(times, (times[-1] // 60 - WEEK + 1) * 60):]
    clean = [t for t in times if not any(a <= t <= b for a, b in busy)]
    minutes = len({t // 60 for t in clean})
    print(f'北京时间 {stamp(times[0])} 至 {stamp(times[-1])}，{len(times)} 次采样，'
          f'排除轮内 {len(times)-len(clean)} 次，轮外 {minutes}/{WEEK} 分钟')
    programs = rules()
    totals = Counter()
    tested, observed = set(), set()
    scratch = ROOT / '.amp/in/orb-backup'
    scratch.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=scratch) as tmp:
        # 每半小时轮换五台。基线与观察各半小时，断采不拼接，观察点不重复。
        start = 0
        for i, t in enumerate(clean):
            if i and (t - clean[i-1] > 90 or any(clean[i-1] < a <= t for a, _ in busy)):
                start = i
            if t - clean[start] < 1800:
                continue
            end = bisect_left(clean, t + 1800, i)
            if end == len(clean) or clean[end] - t > 1890:
                continue
            window = clean[start:end+1]
            if any(b-a > 90 for a, b in zip(window, window[1:])) or any(t < a <= clean[end] for a, _ in busy):
                continue
            pivot = i - start
            start = i
            online = sorted(k for k, row in frames[t].items() if row.split('\t')[2] == '1')
            if not online:
                continue
            offset = sum(totals.values()) * 5 % len(online)
            group = (online[offset:] + online[:offset])[:5]
            tested.update(group)
            observed.update(window[pivot+1:])
            current = candidate = False
            reasons = set()
            for at, old, new, signals in replay(Path(tmp), frames, window, pivot, group, programs):
                if old and not current:
                    print('首次触发', stamp(at))
                current |= old
                candidate |= new
                reasons.update(signals)
            totals[current, candidate] += 1
            if current:
                print(stamp(t), '两者复核' if candidate else '仅现行复核', *sorted(reasons))
    print(f'模拟 {sum(totals.values())} 轮，{len(tested)} 台，观察 {len(observed)} 次；'
          f'均未触发 {totals[False,False]}，仅现行 {totals[True,False]}，均触发 {totals[True,True]}')
    if minutes < WEEK or not observed:
        return 2
    return int(bool(totals[True,False] or totals[True,True]))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('folder', type=Path)
    try:
        raise SystemExit(compare(parser.parse_args().folder))
    except (ValueError, IndexError, OSError, subprocess.CalledProcessError):
        parser.error('请检查样本、轮次记录和正式脚本格式')
