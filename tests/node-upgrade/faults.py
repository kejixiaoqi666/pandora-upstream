"""UPGRADE_DRILL=faults bash tests/node-upgrade/run.sh，限 stack.sh 的隔离环境。"""
import os
import shutil
import signal
import socketserver
import subprocess as sp
import sys
import threading
import time
from pathlib import Path

import check as lab


def control(*args, server=None):
    return sp.check_output(['bash', lab.OPS / 'node-round.sh', *args], text=True,
                           input=server + '\n' if server else None)


def tick(user):
    t = int(os.environ['NODE_ROUND_NOW']) + 60
    lab.set_clock(t)
    with lab.PROBES.open('a') as samples:
        for i in lab.NODES:
            lab.connect(i, user).close()
            print(f'node-{i}\t{t-1}\tok', file=samples)
    print(control('tick').strip())


def main():
    assert __debug__ and os.getppid() == 1 and os.getuid() == 0
    assert lab.sql('SELECT current_database()') == 'pandora_upgrade_e2e'
    serve = int(sys.argv[1])
    assert serve > 1 and Path(f'/proc/{serve}/exe').samefile(lab.BUILD / 'pandora')
    shutil.copytree(lab.BUILD / 'B', lab.DIST)
    echo = socketserver.ThreadingTCPServer(('127.0.0.1', 19999), lab.Echo)
    echo.daemon_threads = True
    threading.Thread(target=echo.serve_forever, daemon=True).start()
    hosts, user = lab.fixture()
    for i in lab.NODES:
        lab.wait(lambda: lab.ready(i, user), '初次真连')
    lab.wait(lambda: all(r[6:8] == ['available', 'B'] for r in lab.fleet().values()), '预检')
    Path('/mnt/clock').mkdir()
    lab.set_clock((int(time.time()) // 86400 - 1) * 86400 + 7200)
    apply = lab.publish(['all'])
    print(apply.communicate(timeout=10)[0])
    assert apply.returncode == 0
    rows = lab.fleet()
    (lab.ROUND / 'pilot-ids').write_text(rows['node-1'][0] + '\n')

    # 只停模拟 systemd 的循环，节点仍能接令、下载、验签并上报暂存。
    pilot = hosts[0][0]
    pilot.send_signal(signal.SIGSTOP)
    tick(user)
    jobs = 'SELECT id FROM server_instance_upgrades'
    lab.wait(lambda: lab.fleet()['node-1'][8] == 'staged', '试点暂存', 15)
    assert Path('/mnt/node-1/lib/pandora-native/upgrade/request').is_file()
    job = lab.sql(jobs)
    assert job and len(job.splitlines()) == 1
    os.kill(serve, signal.SIGKILL)
    lab.wait(lambda: not Path(f'/proc/{serve}/exe').exists(), '旧面板退出')
    control('pause', 'set', 'T-fault')
    control('skip', 'add', 'T-fault', server=rows['node-3'][0])
    pilot.send_signal(signal.SIGCONT)
    lab.wait(lambda: Path('/mnt/node-1/lib/pandora-native/upgrade/applying').exists(), '失联中换装')
    with Path('/mnt/restart.log').open('w') as log:
        panel = sp.Popen([lab.BUILD / 'pandora', 'serve'], stdout=log, stderr=sp.STDOUT)
    lab.wait(lambda: sp.call(['curl', '-fs', '127.0.0.1:9001/readyz'], stdout=sp.DEVNULL) == 0, '面板重启')
    lab.wait(lambda: lab.sql('SELECT status FROM server_instance_upgrades') == 'succeeded' and
             Path('/mnt/node-1/applied').exists(), '重连按实际摘要对账')
    lab.wait(lambda: all(r[2] == 'online' for r in lab.fleet().values()), '恢复会话')
    for _ in range(5):
        tick(user)
        assert lab.sql(jobs) == job, '暂停期间新增任务'
    freeze = Path('/mnt/var/lib/pandora-upgrade/freeze')
    freeze.write_text('kind=rolled-back\nversion=v1\nid=test\n')
    control('pause', 'clear')
    for _ in range(4):
        tick(user)
        assert lab.sql(jobs) == job, '冻结期间新增任务'
    lab.installed('AB', 'A', 'A')
    freeze.unlink()
    for _ in range(12):
        tick(user)
        if not (lab.ROUND / 'round.env').exists():
            break
        lab.wait(lambda: not any(r[8] in ('sent', 'staged') for r in lab.fleet().values()), '解除冻结后安装')
    assert not (lab.ROUND / 'round.env').exists()
    lab.installed('AB', 'AB', 'A')
    assert panel.poll() is None and all(host.poll() is None for host, _ in hosts)
    print('[ OK ] 失联期间安装，重启对账，暂停与冻结零新增，恢复只升仍获授权的 2 号')


if __name__ == '__main__':
    main()
