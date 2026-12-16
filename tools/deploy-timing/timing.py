"""按远端面板成功回执统计部署耗时（只读）。"""

import argparse
import json
import math
import re
import statistics
import subprocess
import sys
from datetime import datetime, timezone

REPO = 'shiheishan/pandora'
SEGMENTS = [('CI绿', 'Release创建'), ('Release创建', 'Release完成'),
            ('Release完成', '单元启动'), ('单元启动', 'prod'),
            ('CI绿', '单元启动'), ('CI绿', 'prod'), ('CI绿', '首次ready'),
            ('dev推送', 'CI绿'), ('单元启动', '首次ready'), ('首次ready', 'prod'),
            ('dev推送', '首次ready'), ('dev推送', 'prod')]


def api(path):
    return json.loads(subprocess.check_output(['gh', 'api', f'repos/{REPO}/{path}']))


def timestamp(value):
    if not value:
        return None
    try:
        return int(datetime.strptime(value, '%Y-%m-%dT%H:%M:%SZ').replace(tzinfo=timezone.utc).timestamp())
    except ValueError:
        return None


def pushes():
    # 仓库活动按游标翻页，不能用提交作者时间或 Actions 入队时间替代推送。
    events = subprocess.check_output([
        'gh', 'api', '--paginate', f'repos/{REPO}/activity?ref=dev&per_page=100',
        '--jq', '.[] | select(.ref == "refs/heads/dev") | [.after,.timestamp,.activity_type] | @tsv'
    ], text=True)
    found = {}
    for line in events.splitlines():
        sha, date, kind = line.split('\t')
        found[sha] = timestamp(date) if sha not in found and kind == 'push' else None
    return found


def receipts():
    remote = subprocess.check_output(['git', 'ls-remote', '--tags', 'origin',
                                      'prod/*', 'prod-failed/*', 'v*'], text=True)
    refs = {name.removeprefix('refs/tags/'): oid for oid, name in
            (line.split() for line in remote.splitlines())}
    # 只复用对象 ID 一致的本地标签，没拉到的新标签直接读 API。
    local = subprocess.check_output(['git', 'for-each-ref', 'refs/tags/prod/',
                                     '--format=%(objectname)%09%(taggerdate:unix)%09%(contents)%00'], text=True)
    tags = {oid: (int(date), message.strip()) for oid, date, message in
            (entry.split('\t', 2) for entry in local.split('\0\n') if entry) if date}
    rows = []
    for name, oid in refs.items():
        if not re.fullmatch(r'prod/v[0-9]+\.[0-9]+\.[0-9]+', name) or name + '^{}' not in refs:
            continue
        version = name.split('/')[1]
        if 'prod-failed/' + version in refs:
            continue
        if oid in tags:
            date, subject = tags[oid]
        else:
            tag = api('git/tags/' + oid)
            date, subject = timestamp(tag['tagger']['date']), tag['message'].strip()
        subject, _, body = subject.partition('\n\n')
        match = re.fullmatch(r'面板回执 [0-9a-f]{40} pandora-upgrade-(\S+) ok', subject)
        if match:
            sha = refs[name + '^{}']
            if refs.get(version + '^{}', refs.get(version)) != sha:
                raise ValueError(f'{version} 版本和回执提交不一致或缺失')
            ready = re.fullmatch(r'first_ready=([0-9]{10})', body)
            rows.append((date, version, sha, match[1], int(ready[1]) if ready else None))
    return sorted(rows, reverse=True)


def actions(sha, version):
    data = api(f'actions/runs?head_sha={sha}&event=push&per_page=100')
    if len(data['workflow_runs']) != data['total_count']:
        raise ValueError('push 记录不全')
    dev = {}
    releases = []
    for run in data['workflow_runs']:
        if run['head_sha'] != sha or run['event'] != 'push':
            continue
        if run['head_branch'] == 'dev':
            key = run['workflow_id']
            if key not in dev or run['id'] > dev[key]['id']:
                dev[key] = run
        elif run['head_branch'] == version and run['path'] == '.github/workflows/release.yml':
            releases.append(run)

    times = {}
    if len(releases) == 1 and releases[0]['conclusion'] == 'success':
        times['Release创建'] = timestamp(releases[0]['created_at'])
        times['Release完成'] = timestamp(releases[0]['updated_at'])
    ends = [timestamp(r['updated_at']) for r in dev.values()]
    if (ends and None not in ends and any(r['conclusion'] == 'success' for r in dev.values())
            and all(r['conclusion'] in ('success', 'neutral', 'skipped') for r in dev.values())
            and (not times.get('Release创建') or max(ends) <= times['Release创建'])):
        times['CI绿'] = max(ends)
    return times


def duration(start, end):
    if start is None or end is None or end < start:
        return None
    return end - start


def summary(values):
    known = sorted(v for v in values if v is not None)
    n = len(known)
    if not n:
        return f'未知\t未知\t未知\t{len(values)}'
    hits = sum(v <= 900 for v in known)
    p95 = known[math.ceil(n * .95) - 1]
    return f'{statistics.median(known):g}\t{p95}\t{hits}/{n} ({hits/n:.1%})\t{len(values)-n}'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('-n', type=int, default=10, help='最近成功回执数（默认 10）')
    count = parser.parse_args().n
    if count < 1:
        parser.error('次数必须为正数')
    rows = receipts()[:count]
    try:
        pushed = pushes()
    except (subprocess.CalledProcessError, ValueError) as exc:
        print(f'dev 推送未知：{exc}', file=sys.stderr)
        pushed = {}
    print(f'成功回执 {len(rows)}/{count}，耗时单位：秒。单元启动和 prod 收件均不能代替首次 ready。')
    columns = {f'{a}→{b}': [] for a, b in SEGMENTS}
    print('版本', '提交', *columns, sep='\t')
    for date, version, sha, unit, ready in rows:
        try:
            times = actions(sha, version)
        except (subprocess.CalledProcessError, ValueError) as exc:
            print(f'{version} Actions 未知：{exc}', file=sys.stderr)
            times = {}
        try:
            times['单元启动'] = int(datetime.strptime(unit, '%Y%m%dT%H%M%SZ').replace(tzinfo=timezone.utc).timestamp())
        except ValueError:
            pass
        times['prod'] = date
        start = times.get('单元启动')
        if start is not None and ready is not None and start <= ready <= date:
            times['首次ready'] = ready
        push = pushed.get(sha)
        if push is not None and all(push <= t for t in times.values() if t is not None):
            times['dev推送'] = push
        for (a, b), values in zip(SEGMENTS, columns.values()):
            values.append(duration(times.get(a), times.get(b)))
        print(version, sha[:10], *('未知' if v[-1] is None else v[-1] for v in columns.values()), sep='\t')
    print('区间\t中位数\tP95\t≤15分钟\t未知数')
    for name, values in columns.items():
        print(name, summary(values), sep='\t')


if __name__ == '__main__':
    try:
        main()
    except (OSError, subprocess.CalledProcessError, ValueError) as error:
        sys.exit(str(error))
