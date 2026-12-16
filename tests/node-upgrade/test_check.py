"""只对观测器注入故障，不写任务或调用升级入口。"""
import os
import socket
import unittest
from unittest.mock import patch

with patch.dict(os.environ, BUILD='.', OPS='.', PANDORA_PDND_DIST_DIR='.'):
    import check


class ObserverTest(unittest.TestCase):
    def test_tasks(self):
        paths = ('ABC', 'AB', 'AC')
        hashes = dict(A='a', B='b', C='c')
        tasks = ['node-1|A|a|B|102|b|succeeded', 'node-1|B|b|C|103|c|succeeded',
                 'node-2|A|a|B|102|b|succeeded', 'node-3|A|a|C|103|c|succeeded']
        check.check_tasks(tasks, paths, hashes)
        for fault, records in {
            '漏发': tasks[:-1],
            '重复下发': tasks + tasks[-1:],
            '错包': tasks[:-1] + [tasks[-1].replace('|c|', '|b|')],
            '排空时提前下发': tasks[:3] + ['node-2|B|b|C|103|c|succeeded'] + tasks[3:],
        }.items():
            with self.subTest(fault=fault), self.assertRaises(AssertionError):
                check.check_tasks(records, paths, hashes)

    def test_rejected_then_skipped(self):
        hashes = {v: v.lower() for v in 'ABCDE'}
        tasks = ['node-3|A|a|D|104|d|failed:signature_invalid', 'node-3|A|a|E|105|e|succeeded']
        paths = ('A', 'A', 'AE')
        check.check_tasks(tasks, paths, hashes, rejected=True)
        for records in [tasks[1:], tasks[::-1], [tasks[0].replace('signature_invalid', 'download_failed'), tasks[1]],
                        [tasks[0], tasks[1].replace('|A|a|', '|D|d|')]]:
            with self.subTest(records=records), self.assertRaises(AssertionError):
                check.check_tasks(records, paths, hashes, rejected=True)

    @patch('builtins.print')
    def test_new_connection_coverage(self, output):
        samples = [(t, t + .001, '') for t in (1, 1.01, 1.02, 1.03)]
        window = [(1.005, 1.025)]
        check.verify_samples(1, 'AB', samples, window)
        self.assertIn('新连 2 次，失败 0 次', output.call_args.args[0])
        for fault, records, windows in [
            ('漏记交接', samples, []),
            ('窗口内没有发起', samples[:1] + samples[-1:], window),
            ('采样停顿', samples + [(2, 2.001, '')], window),
            ('失败后恢复', samples[:1] + [(1.01, 1.011, 'reset')] + samples[2:], window),
        ]:
            with self.subTest(fault=fault), self.assertRaises(AssertionError):
                check.verify_samples(1, 'AB', records, windows)

    @patch('builtins.print')
    @patch('check.time.sleep')
    def test_traffic(self, sleep, output):
        old, new = ('A', 'node-1'), ('new', 'node-1')
        expected = {old: check.expected_bytes(1, 2), new: check.expected_bytes(2, 2)}
        actual = {old: (2052, 2058, 4110), new: (2056, 2062, 4118),
                  ('A', 'quota'): (0, 0, 4110), ('new', 'quota'): (0, 0, 4118)}

        def run(first, last):
            with patch('check.time.monotonic', side_effect=[0, 60, 140]), \
                    patch('check.panel_bytes', side_effect=[first, last]):
                check.verify_traffic({'A': None, 'new': None}, expected.copy())

        run({}, actual)
        for fault, diff in {
            '旧连漏一帧': {old: (1028, 1031, 2059)},
            '新连迟到重记': {new: (3084, 3093, 6177)},
            '方向反了': {old: (2058, 2052, 4110)},
            '新旧互抵': {old: actual[new], new: actual[old]},
            '计费漏一字节': {new: (2056, 2062, 4117)},
            '额度重复扣': {('A', 'quota'): (0, 0, 8220)},
        }.items():
            with self.subTest(fault=fault), self.assertRaises(AssertionError):
                run(actual if fault == '新连迟到重记' else {}, actual | diff)

    def test_bad_new_echo(self):
        client, peer = socket.socketpair()
        with client, peer, patch.object(check, 'connect', return_value=client) as connect:
            peer.sendall(bytes(1024) + b'ack')
            with self.assertRaisesRegex(ConnectionError, '新连接'):
                check.new_echo(1, None)
            connect.assert_called_once()

    def test_interrupted_stream(self):
        client, peer = socket.socketpair()
        with client, peer, patch.object(check, 'connect', return_value=client) as connect:
            peer.settimeout(3)
            flow = check.Flow(1, None)
            for _ in range(6):
                peer.sendall(check.exact(peer, 1024) + b'ack')
            check.exact(peer, 1024)
            peer.shutdown(socket.SHUT_WR)
            flow.worker.join(3)
            with self.assertRaises(ConnectionError):
                flow.close()
            connect.assert_called_once()


if __name__ == '__main__':
    unittest.main()
