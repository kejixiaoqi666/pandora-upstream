"""正式面板和节点。只注入发布包，由面板收敛或 pandora fleet upgrade 下发，核对任务、实装摘要及原连接。"""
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
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HERE = Path(__file__).resolve().parent
BUILD = Path(os.environ['BUILD'])
DIST = Path(os.environ['PANDORA_PDND_DIST_DIR'])
FLEET = ['/mnt/opt/pandora/bin/pandora', 'fleet', 'servers']
NODES = (1, 2, 3)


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


def fixture(meters=None, **runtime):
    token = post('auth/login', {'email': os.environ['ADMIN_EMAIL'],
                                'password': Path('/mnt/admin-pass').read_text().strip()})['access_token']

    def admin(path, **body):
        return post(path, body, token)

    pool = admin('node-pools', code='upgrade', name='Upgrade')['id']
    hosts = []
    for i in NODES:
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
            'upgrade': {'allow_http': True}, 'runtime': {'allow_private_destinations': True, **runtime},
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

    def member(name):
        reg = post('auth/register/start', {'email': f'{name}@example.test'}, public=True)
        user = post('auth/register/complete', {'registration_token': reg['registration_token'],
                    'code': reg.get('dev_code', ''), 'password': 'Test!' + uuid.uuid4().hex}, public=True)['user_id']
        admin('orders/manual', user_id=user, plan_id=plan['id'], price_id=plan['prices'][0]['id'],
              reason='upgrade e2e', settlement='grant')
        return uuid.UUID(sql(f"SELECT proxy_uuid FROM subscriptions WHERE user_id='{uuid.UUID(user)}' AND status='active'"))

    # 就绪重试单独用一个账号，不混进确定成功的流量。
    if meters is not None:
        for role in ('A', 'middle', 'new'):
            meters[role] = member(role.lower())
    return hosts, member('member')


class Echo(socketserver.StreamRequestHandler):
    def handle(self):
        if self.rfile.read(4) != b'ping':
            return
        self.wfile.write(b'ping')
        while data := self.rfile.read(1024):
            self.wfile.write(data + b'ack')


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


def new_echo(i, user):
    with connect(i, user) as sock:
        data = os.urandom(1024)
        sock.sendall(data)
        if exact(sock, len(data) + 3) != data + b'ack':
            raise ConnectionError('新连接回声内容不符')


def sample(i, user, stop):
    samples = []
    while not stop.is_set():
        start = time.monotonic()
        error = ''
        try:
            new_echo(i, user)
        except OSError as e:
            error = repr(e)
        samples.append((start, time.monotonic(), error))
        stop.wait(.01)
    return samples


def metrics(samples):
    times = sorted((end - start) * 1000 for start, end, error in samples if not error)
    result = f'新连 {len(samples)} 次，失败 {len(samples) - len(times)} 次'
    if times:
        result += f'，成功 p95 {times[-1-len(times)//20]:.2f} ms，最大 {times[-1]:.2f} ms'
    return result


def verify_samples(i, path, samples, windows):
    name = f'node-{i}'
    assert len(samples) >= 2 and len(windows) == len(path) - 1, (name, len(samples), windows)
    gap = max(b[0] - a[0] for a, b in zip(samples, samples[1:]))
    print(f'{name} 全程 {metrics(samples)}，最大发起间隔 {gap*1000:.2f} ms')
    for old, new, (start, end) in zip(path, path[1:], windows):
        during = [s for s in samples if start <= s[0] < end]
        print(f'{name} {old}→{new} reload {(end-start)*1000:.2f} ms，{metrics(during)}')
        assert samples[0][1] < start and during and samples[-1][0] >= end, (name, old, new, '未覆盖交接')
    failures = [s for s in samples if s[2]]
    assert not failures, (name, failures[:3])
    assert gap <= .25, (name, '采样间隔过大', gap)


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
                if exact(self.sock, len(data) + 3) != data + b'ack':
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


def expected_bytes(connections, frames):
    # VLESS 头不计费；每条连接首包 ping，随后每帧回声多带三个确认字节。倍率为 1。
    up = 4 * connections + 1024 * frames
    down = 4 * connections + 1027 * frames
    return up, down, up + down


def panel_bytes(meters):
    roles = ','.join(f"('{role}', '{key}'::uuid)" for role, key in meters.items())
    rows = sql(f'''WITH members AS (
                       SELECT s.id, m.role FROM subscriptions s JOIN (VALUES {roles}) m(role, proxy)
                       ON s.proxy_uuid=m.proxy)
                   SELECT m.role, n.name, sum(t.upload_bytes), sum(t.download_bytes), sum(t.billed_bytes)
                   FROM members m JOIN node_user_traffic_hourly t ON t.subscription_id=m.id
                   JOIN nodes n ON n.id=t.node_id GROUP BY m.role, n.name
                   UNION ALL
                   SELECT m.role, 'quota', 0, 0, sum(q.consumed) FROM members m
                   JOIN quota_balances q ON q.subscription_id=m.id WHERE q.metric='traffic.bytes'
                   GROUP BY m.role''')
    return {(role, node): tuple(map(int, values))
            for role, node, *values in (row.split('|') for row in rows.splitlines())}


def verify_traffic(meters, expected):
    for role in meters:
        total = sum(v[2] for (r, _), v in expected.items() if r == role)
        expected[role, 'quota'] = (0, 0, total)
    # Welcome 默认 60 秒 ±10%。停流后再跨两个周期，避免刚好追平时漏看下一轮重记。
    end = time.monotonic() + 135
    while True:
        actual = panel_bytes(meters)
        for key, values in actual.items():
            assert key in expected and all(a <= e for a, e in zip(values, expected[key])), (key, values, expected.get(key))
        if time.monotonic() >= end:
            break
        time.sleep(5)
    assert actual == expected, {k: (actual.get(k), v) for k, v in expected.items() if actual.get(k) != v}
    for key, values in sorted(actual.items()):
        print('[ OK ]', *key, '上行、下行、计费（字节）', *values)


def fleet():
    rows = sp.check_output(FLEET, text=True).splitlines()
    return {row[1]: row for row in (line.split('\t') for line in rows)}


def check_tasks(tasks, paths, hashes, rejected=False):
    expected = []
    for i, path in enumerate(paths, 1):
        if rejected and i == 3:
            expected.append(f'node-3|A|{hashes["A"]}|D|104|{hashes["D"]}|failed:signature_invalid')
        for old, new in zip(path, path[1:]):
            serial = {'B': 102, 'C': 103, 'D': 104, 'E': 105}[new]
            expected.append(f'node-{i}|{old}|{hashes[old]}|{new}|{serial}|{hashes[new]}|succeeded')
    assert tasks == expected, (tasks, expected)


def installed(*paths, rejected=False):
    hashes = {v: hashlib.sha256(next((BUILD / v).glob('pandora-native-*')).read_bytes()).hexdigest()
              for v in 'ABCDE' if (BUILD / v).is_dir()}
    tasks = sql('''SELECT s.name, u.from_version, u.from_sha256, u.target_version, u.target_serial,
                          u.target_sha256, CASE WHEN u.status='failed' AND u.staged_at IS NULL
                          THEN u.status || ':' || u.reason_code ELSE u.status END FROM server_instance_upgrades u
                   JOIN servers s ON s.id=u.server_id ORDER BY s.name, u.created_at, u.id''')
    check_tasks(tasks.splitlines(), paths, hashes, rejected)
    rows = fleet()
    for i, path in enumerate(paths, 1):
        version = path[-1]
        name = f'node-{i}'
        row = rows[name]
        expected = hashes[version]
        home = Path('/mnt') / name
        received = re.findall(r'^upgrade-received (\S+)$', (home / 'log').read_text(), re.M)
        jobs = sql("SELECT u.id FROM server_instance_upgrades u JOIN servers s ON s.id=u.server_id "
                   f"WHERE s.name='{name}' ORDER BY u.created_at").splitlines()
        assert received == jobs, (name, received, jobs)
        assert row[2:6] == ['online', version, '1', '1'] and row[11] == expected, row
        assert hashlib.sha256((home / 'bin/pandora-native').read_bytes()).hexdigest() == expected
        if version == 'A':
            assert not (home / 'applied').exists()
        else:
            assert (home / 'applied').read_text().splitlines() == [
                f'{hashes[v]}  /usr/local/bin/pandora-native' for v in path[1:]], name
        print(f'[ OK ] {name} 任务、实装及上报 {path} {expected[:12]}')


def main():
    assert os.getpid() > 1 and os.getuid() == 0 and __debug__
    assert sql('SELECT current_database()') == 'pandora_upgrade_e2e'
    shutil.copytree(BUILD / 'B', DIST)
    echo = socketserver.ThreadingTCPServer(('127.0.0.1', 19999), Echo)
    echo.daemon_threads = True
    threading.Thread(target=echo.serve_forever, daemon=True).start()
    meters = {}
    hosts, user = fixture(meters)
    for i in NODES:
        wait(lambda: ready(i, user), f'节点 {i} 初次真连')
    print('[ OK ] 三台 A 均已接入，订阅用户真连成功')
    wait(lambda: all(r[4:8] == ['1', '1', 'available', 'B'] for r in fleet().values()), '初始预检')
    installed('A', 'A', 'A')
    flows = [Flow(i, meters['A']) for i in NODES]
    stop = threading.Event()
    with ThreadPoolExecutor(max_workers=len(NODES)) as pool:
        probes = [pool.submit(sample, i, meters['new'], stop) for i in NODES]
        try:
            drill = os.environ.get('UPGRADE_DRILL')
            if drill == 'rapid':
                paths, roles = ('ABE', 'ACE', 'AE'), ('middle', 'middle', 'A')
                expected = rapid(flows, meters['middle'])
            else:
                paths, roles = ('AD', 'ABD', 'A'), ('A', 'middle', 'A')
                expected = converge(flows, meters['middle'])
            assert all(host.poll() is None for host, _ in hosts)
            for i, role in zip(NODES, roles):
                connect(i, user).close()
                finish(flows, expected, i, role)
        finally:
            stop.set()
    for i, path, probe in zip(NODES, paths, probes):
        # 没交接过的机器没有这个文件
        times = Path(f'/mnt/node-{i}/reload-times')
        lines = times.read_text().splitlines() if times.exists() else []
        verify_samples(i, path, probe.result(), [tuple(map(float, line.split())) for line in lines])
        count = len(probe.result())
        expected['new', f'node-{i}'] = expected_bytes(count, count)
    verify_traffic(meters, expected)
    if drill != 'rapid':
        # 停流后又过了两拍以上：在目标上的两台都没稳定满 10 分钟，收敛没有给 3 号发
        installed(*paths)
        print('[ OK ] 已升的机器稳定之前，收敛没有给 3 号下发')


def finish(flows, expected, i, role):
    flow = flows[i-1]
    count = flow.count
    wait(lambda: flow.error or flow.count > count, '交接后原连接仍有数据', 5)
    frames = flow.close()
    expected[role, f'node-{i}'] = expected_bytes(1, frames)
    print(f'[ OK ] node-{i} 主动结束 {role} 连接，连续回声 {frames} 次，重连 0 次')


def rollout(*args):
    return sp.check_output([*FLEET[:-1], 'rollout', *args], text=True)


def rollout_view():
    view = json.loads(rollout('--json'))
    return view, {m['server_name']: (m['decision'], m['reason']) for m in view['machines']}


def porcelain(**want):
    status = dict(line.split('=', 1) for line in rollout('--porcelain').splitlines())
    assert {k: status.get(k) for k in want} == want, status


def jobs():
    return sql('SELECT count(*) FROM server_instance_upgrades')


def upgrade_now(name):
    """经本机套接字点名升级，返回面板对这台的结果（sent 或没下发的原因码）。"""
    out = sp.check_output([*FLEET[:-1], 'upgrade', fleet()[name][0]], text=True)
    return out.split('\t')[1]


def stage(version, signature=None):
    """把 version 换成面板托管的节点包：整个安装目录换掉。signature 给出时换上那一版的签名（同一把密钥签的另一份清单）。"""
    candidate = shutil.copytree(BUILD / version, DIST.parent / version)
    if signature:
        shutil.copy(BUILD / signature / 'pdnd-manifest.json.sig', candidate)
    DIST.rename(DIST.parent / ('old-' + version))
    candidate.rename(DIST)


def converge(flows, middle_user):
    """面板收敛下发：试点先升，上一代没排空时不发，撤回的版本不发，下一版直升，放量受已升机器是否稳定限制。"""
    expected = {}
    ids = {name: row[0] for name, row in fleet().items()}
    out = rollout('set', '--mode', 'on', '--pilot', ids['node-2'])
    assert out.startswith('mode\ton\t'), out
    # serve 起来两分钟后才有第一拍：跟随把 B 定为目标，开着下发的那一拍给试点建任务并下发
    wait(lambda: fleet()['node-2'][3] == 'B', '收敛给试点下发并装好 B', 240)
    for flow in flows:
        flow.check()
    installed('A', 'AB', 'A')
    assert sql('SELECT count(*), count(created_by) FROM server_instance_upgrades') == '1|0', '任务应只有一条、没有发起人'
    porcelain(MODE='on', TARGET_VERSION='B', TARGET_SERIAL='102', STATE='soaking', REASON='limit',
              TOTAL='3', ON_TARGET='1', OPEN='0', WAITING='2', ATTENTION='')
    print('[ OK ] 收敛只给试点 node-2 下发并装好 B，另外两台在等它稳定')

    # 试点上 A 的长连接还在，上一代没排空。另外两台先排除，下一版只可能发给试点
    for name in ('node-1', 'node-3'):
        rollout('exclude', ids[name], '--why', '演练：只看试点')
    stage('C')
    wait(lambda: rollout_view()[0]['target']['version'] == 'C', '跟随把 C 定为目标', 90)
    assert rollout_view()[1]['node-2'] == ('wait', 'draining')
    assert fleet()['node-2'][6:8] == ['draining', 'C']
    assert upgrade_now('node-2') == 'draining'
    assert jobs() == '1'
    print('[ OK ] 试点上一代没排空：收敛在等，点名升级也被拒，没有新任务')

    # 撤回 C 后放开 1 号：没撤回的话它就是这一拍要发的那台
    sp.run([*FLEET[:-1], 'withdraw', 'C'], check=True)
    rollout('include', ids['node-1'])
    view, machines = rollout_view()
    assert (view['state'], view['reason'], machines['node-1']) == ('blocked', 'version_withdrawn', ('skip', 'version_withdrawn')), view
    time.sleep(70)
    assert jobs() == '1', '撤回后仍下发'
    print('[ OK ] 撤回 C 后过了一拍，收敛没有下发')

    # 放入 D：跟随换目标，1 号从 A 直升 D；试点仍在排空，3 号仍在排除名单
    stage('D')
    wait(lambda: fleet()['node-1'][3] == 'D', '收敛给 1 号下发并装好 D', 150)
    for flow in flows:
        flow.check()
    installed('AD', 'AB', 'A')
    print('[ OK ] 收敛跳过撤回的 C，给 1 号下发并装好 D')

    # 结束试点上跨过 A→B 交接的连接，排空后它就能升了；1 号刚装好 D 还没稳定满 10 分钟，收敛按放量上限等着，点名升级照发
    finish(flows, expected, 2, 'A')
    flows[1] = Flow(2, middle_user)
    wait(lambda: fleet()['node-2'][6:8] == ['available', 'D'], '试点排空完成')
    assert rollout_view()[1]['node-2'] == ('wait', 'limit')
    assert upgrade_now('node-2') == 'sent'
    wait(lambda: fleet()['node-2'][3] == 'D', '试点装好 D')
    for flow in flows:
        flow.check()
    installed('AD', 'ABD', 'A')

    # 3 号放回来：在目标上的两台都没稳定满 10 分钟，它只能等
    rollout('include', ids['node-3'])
    porcelain(TARGET_VERSION='D', STATE='soaking', REASON='limit', TOTAL='3', ON_TARGET='2', OPEN='0', WAITING='1')
    print('[ OK ] 排空后试点直升 D；3 号等已升的机器稳定')
    return expected


def rapid(flows, middle_user):
    expected = {}

    def send(i, version):
        name = f'node-{i}'
        wait(lambda: fleet()[name][6:8] == ['available', version], name + ' 可升 ' + version)
        sp.run([*FLEET[:-1], 'upgrade', fleet()[name][0]], check=True)
        if version == 'D':
            wait(lambda: fleet()[name][8:10] == ['failed', 'signature_invalid'], '拒绝坏签名')
        else:
            wait(lambda: fleet()[name][3] == version, name + ' 安装 ' + version)
        for flow in flows:
            flow.check()

    send(1, 'B')
    for version, i in [('C', 2), ('D', 3), ('E', 3)]:
        # 用同一把密钥对另一份清单的合法签名，排除缺文件、格式错误或未知密钥。
        stage(version, 'C' if version == 'D' else None)
        send(i, version)
        if version == 'D':
            installed('AB', 'AC', 'A', rejected=True)
            print('[ OK ] 3 号拒绝 D，未暂存、未安装，仍运行 A')
    installed('AB', 'AC', 'AE', rejected=True)
    for i in (1, 2):
        wait(lambda: fleet()[f'node-{i}'][6:8] == ['draining', 'E'], f'{i} 号排空中')
        finish(flows, expected, i, 'A')
        flows[i-1] = Flow(i, middle_user)
        send(i, 'E')
    installed('ABE', 'ACE', 'AE', rejected=True)
    return expected


if __name__ == '__main__':
    main()
