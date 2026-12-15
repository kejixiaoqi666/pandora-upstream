"""正式面板、节点和调度脚本。只注入时钟、探测样本和发布包，核对任务、实装摘要及原连接。"""
import hashlib
import json
import os
import re
import shutil
import socket
import socketserver
import struct
import subprocess as sp
import threading
import time
import urllib.error
import urllib.request
import uuid
from pathlib import Path

HERE = Path(__file__).resolve().parent
BUILD = Path(os.environ['BUILD'])
OPS = Path(os.environ['OPS'])
DIST = Path(os.environ['PANDORA_PDND_DIST_DIR'])
ROUND = Path('/mnt/var/lib/pandora-node-round')
PROBES = Path('/mnt/probes/nodes.tsv')
CLI = ['bash', OPS / 'prod-upgrade.sh']
FLEET = ['/mnt/opt/pandora/bin/pandora', 'fleet', 'servers']


def wait(condition, name, seconds=60):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        if condition():
            return
        time.sleep(.3)
    raise TimeoutError(name)


def sql(query):
    return sp.check_output([os.environ['PSQL'], '-XqAt', '-v', 'ON_ERROR_STOP=1', '-c', query], text=True).strip()


def post(path, body, token=None, public=False):
    headers = {'Content-Type': 'application/json', 'Idempotency-Key': str(uuid.uuid4())}
    if token:
        headers['Authorization'] = 'Bearer ' + token
    url = f'http://127.0.0.1:{9000 if public else 9001}/v1/{path}'
    req = urllib.request.Request(url, json.dumps(body).encode(), headers)
    try:
        with urllib.request.urlopen(req, timeout=10) as response:
            return json.load(response)
    except urllib.error.HTTPError as e:
        raise RuntimeError(path, e.code, json.load(e).get('error')) from e


def fixture():
    token = post('auth/login', {'email': os.environ['ADMIN_EMAIL'],
                                'password': Path('/mnt/admin-pass').read_text().strip()})['access_token']

    def admin(path, **body):
        return post(path, body, token)

    pool = admin('node-pools', code='upgrade', name='Upgrade')['id']
    hosts = []
    for i in (1, 2):
        name = f'node-{i}'
        dns = f'{name}.example.test'
        server = admin('servers', name=name, hostname=dns, public_ipv4=f'203.0.113.{i}')['id']
        node = admin('nodes', name=name, server_id=server, pool_ids=[pool], node_type='vless',
                     server_host=dns, server_port=18000+i, traffic_rate=1, display_name=name,
                     protocol_config={'network': 'tcp', 'tls': False})
        boot = admin(f'servers/{server}/bootstrap-token')
        address = re.search(r"--panel\s+'([^']+)'", boot['install_command'])[1]
        fingerprint = re.search(r"--ca-sha256\s+'([^']+)'", boot['install_command'])[1]
        home = Path('/mnt') / name
        for d in ['bin', 'lib/pandora-native', 'lib/pandora-native-upgrade', 'units']:
            (home / d).mkdir(parents=True)
        shutil.copy(next((BUILD / 'A').glob('pandora-native-*')), home / 'bin/pandora-native')
        shutil.copy(HERE / 'systemctl', home / 'bin/systemctl')
        (home / 'bin/systemctl').chmod(0o700)
        (home / 'units/pandora-native-upgrade.path').touch()
        (home / 'config.json').write_text(json.dumps({
            'cache_dir': str(home / 'cache'), 'panel': {'address': address, 'identity_dir': str(home / 'identity')},
            'upgrade': {'allow_http': True}, 'runtime': {'allow_private_destinations': True},
        }))
        notify = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM)
        notify.bind(str(home / 'notify'))
        with (home / 'log').open('w') as log:
            host = sp.Popen(['unshare', '-m', 'bash', HERE / 'host.sh', address, fingerprint], cwd=home,
                            stdin=sp.PIPE, stdout=log, stderr=sp.STDOUT, env={'PATH': '/usr/bin:/bin'})
        host.stdin.write(boot['token'].encode() + b'\n')
        host.stdin.close()
        hosts.append((host, notify))

        def enrolled():
            if host.poll() is not None:
                raise RuntimeError(name, '接入失败', host.returncode)
            # 草稿服务器即使已建立会话也显示 offline，激活节点后才会转为 ready。
            return f'{name}\toffline\tA\t' in sp.check_output(FLEET, text=True)

        wait(enrolled, name + ' 接入')
        admin(f"nodes/{node['id']}/activate", row_version=node['row_version'])
    plan = admin('plans', kind='subscription', name='E2E', visibility='public', traffic_bytes=10737418240,
                 pool_ids=[pool], publish=True, prices=[{'billing_interval': 'month', 'interval_count': 1, 'unit_amount': 1000}])['plan']
    reg = post('auth/register/start', {'email': 'member@example.test'}, public=True)
    user = post('auth/register/complete', {'registration_token': reg['registration_token'],
                'code': reg.get('dev_code', ''), 'password': 'Test!' + uuid.uuid4().hex}, public=True)['user_id']
    admin('orders/manual', user_id=user, plan_id=plan['id'], price_id=plan['prices'][0]['id'],
          reason='upgrade e2e', settlement='grant')
    return hosts, uuid.UUID(sql("SELECT proxy_uuid FROM subscriptions WHERE status='active'"))


class Echo(socketserver.BaseRequestHandler):
    def handle(self):
        while data := self.request.recv(4096):
            self.request.sendall(data)


def exact(s, n):
    data = bytearray()
    while len(data) < n:
        chunk = s.recv(n - len(data))
        if not chunk:
            raise ConnectionError('连接提前关闭')
        data.extend(chunk)
    return data


def connect(i, user):
    # VLESS TCP 首包，目标是同一网络空间里的回声服务。
    s = socket.create_connection(('127.0.0.1', 18000+i), timeout=3)
    s.sendall(b'\0'+user.bytes+b'\0\1'+struct.pack('!H', 19999)+b'\1'+socket.inet_aton('127.0.0.1')+b'ping')
    if exact(s, 6) != b'\0\0ping':
        s.close()
        raise ConnectionError('VLESS 握手失败')
    return s


def ready(i, user):
    try:
        connect(i, user).close()
        return True
    except OSError:
        return False


class Flow:
    def __init__(self, i, user):
        self.sock = connect(i, user)
        self.count = 0
        self.stop = threading.Event()
        self.error = None
        self.worker = threading.Thread(target=self.transfer, daemon=True)
        self.worker.start()

    def transfer(self):
        try:
            while not self.stop.is_set():
                data = struct.pack('!Q', self.count) + os.urandom(1016)
                self.sock.sendall(data)
                if exact(self.sock, len(data)) != data:
                    raise ConnectionError('长连接断开或回声内容不符')
                self.count += 1
                self.stop.wait(.05)
        except OSError as e:
            self.error = e

    def check(self):
        if self.error:
            raise self.error

    def close(self):
        self.stop.set()
        self.worker.join(4)
        self.check()
        assert not self.worker.is_alive() and self.count > 5
        self.sock.close()
        return self.count


def fleet():
    rows = sp.check_output(FLEET, text=True).splitlines()
    return {row[1]: row for row in (line.split('\t') for line in rows)}


def installed(versions):
    rows = fleet()
    for i, version in enumerate(versions, 1):
        name = f'node-{i}'
        row = rows[name]
        expected = hashlib.sha256(next((BUILD / version).glob('pandora-native-*')).read_bytes()).hexdigest()
        home = Path('/mnt') / name
        assert row[2:6] == ['online', version, '1', '1'] and row[11] == expected, row
        assert hashlib.sha256((home / 'bin/pandora-native').read_bytes()).hexdigest() == expected
        if version == 'A':
            assert not (home / 'applied').exists()
        else:
            assert (home / 'applied').read_text().split() == [expected, '/usr/local/bin/pandora-native']
        print(f'[ OK ] {name} 已装及上报 {version} {expected[:12]}')


def upgrade(user, flows, target, names, probe_ids):
    plan = sp.run([*CLI, 'plan', 'nodes', *names], text=True, stdout=sp.PIPE)
    print(plan.stdout)
    plan.check_returncode()
    plan_id = re.search(r'^计划号：(p[0-9a-f]+)', plan.stdout, re.M)[1]
    active = ROUND / 'round.env'
    history = ROUND / 'history.tsv'
    before = history.read_text().splitlines() if history.exists() else []
    apply = sp.Popen([*CLI, 'apply', plan_id], text=True, stdout=sp.PIPE)
    wait(lambda: active.exists() or apply.poll() is not None, '开轮', 15)
    green = 0
    for minute in range(1, 10):
        if not active.exists():
            break
        for flow in flows:
            flow.check()
        t = int(os.environ['NODE_ROUND_NOW']) + 60
        os.environ['NODE_ROUND_NOW'] = str(t)
        with PROBES.open('a') as samples:
            for i in probe_ids:
                connect(i, user).close()
                print(f'node-{i}\t{t-1}\tok', file=samples)
        out = sp.check_output(['bash', OPS / 'node-round.sh', 'tick'], text=True)
        print(f'{target} +{minute}m {out.strip()}')
        green = green + 1 if out.startswith('健康闸：ok') else 0
        if minute == 1:
            def finished():
                row = fleet()[f'node-{probe_ids[0]}']
                if row[8] == 'failed':
                    raise RuntimeError(row)
                return row[8] == 'succeeded' and row[3] == target
            wait(finished, f'{target} 下发和安装', 45)
    assert not active.exists(), active.read_text()
    result = apply.communicate(timeout=10)[0]
    print(result)
    assert green >= 2, green
    assert not (ROUND / 'last.env').exists()
    catchup = ROUND / 'catchup-ids'
    assert not catchup.exists() or catchup.stat().st_size == 0
    # apply 可在升后观察结束前返回，单独核对最终收轮及未升级名单。
    after = history.read_text().splitlines()
    assert after and after[:-1] == before, after
    record = after[-1].split('\t')
    rows = fleet()
    serial = '102' if target == 'B' else '103'
    assert record[2:6] == ['manual', target, serial, 'ok'], record
    assert record[7] == ','.join(rows[name][0] for name in names), record
    assert record[9] == record[10] and record[9].split(':')[0] == rows[f'node-{probe_ids[0]}'][0], record
    if target == 'B':
        assert apply.returncode == 3 and re.search('升前真连.*node-2', result)
        assert record[11:] == ['', rows['node-2'][0], rows['node-2'][0]], record
    else:
        assert apply.returncode == 0
        assert record[11:] == ['', ''], record
    tasks = sql('''SELECT s.name, u.target_version, u.status, u.target_sha256=i.binary_sha256
                   FROM server_instance_upgrades u JOIN servers s ON s.id=u.server_id
                   JOIN server_instances i ON i.id=u.instance_id ORDER BY s.name''')
    print(tasks)
    assert tasks == 'node-1|B|succeeded|t' + ('\nnode-2|C|succeeded|t' if target == 'C' else '')


def main():
    assert os.getpid() > 1 and os.getuid() == 0 and __debug__
    assert sql('SELECT current_database()') == 'pandora_upgrade_e2e'
    shutil.copytree(BUILD / 'B', DIST)
    echo = socketserver.ThreadingTCPServer(('127.0.0.1', 19999), Echo)
    echo.daemon_threads = True
    threading.Thread(target=echo.serve_forever, daemon=True).start()
    hosts, user = fixture()
    for i in (1, 2):
        wait(lambda: ready(i, user), f'节点 {i} 初次真连')
    print('[ OK ] 两台 A 均已接入，订阅用户真连成功')
    wait(lambda: all(r[4:8] == ['1', '1', 'available', 'B'] for r in fleet().values()), '初始预检')
    installed('AA')
    # 只推进调度器时钟。用过去的北京时间 10:00，数据库里的真实任务时间仍在开轮之后。
    os.environ['NODE_ROUND_NOW'] = str((int(time.time()) // 86400 - 1) * 86400 + 7200)
    flows = [Flow(i, user) for i in (1, 2)]
    upgrade(user, flows, 'B', ['node-1', 'node-2'], [1])
    installed('BA')
    shutil.copytree(BUILD / 'C', DIST, dirs_exist_ok=True)
    wait(lambda: fleet()['node-1'][6:8] == ['draining', 'C'], '旧连接排空中')
    print('[ OK ] node-1 仍在排空 A 的旧连接，单独点名 node-2 升 C')
    upgrade(user, flows, 'C', ['node-2'], [2, 1])
    installed('BC')
    assert all(host.poll() is None for host, _ in hosts)
    for i, flow in enumerate(flows, 1):
        connect(i, user).close()
        count = flow.count
        wait(lambda: flow.error or flow.count > count, '交接后原连接仍有数据', 5)
        print(f'[ OK ] node-{i} 新连接成功，原连接连续回声 {flow.close()} 次，重连 0 次')


if __name__ == '__main__':
    main()
