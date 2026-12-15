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

    def test_interrupted_stream(self):
        client, peer = socket.socketpair()
        with client, peer, patch.object(check, 'connect', return_value=client) as connect:
            peer.settimeout(3)
            flow = check.Flow(1, None)
            for _ in range(6):
                peer.sendall(check.exact(peer, 1024))
            check.exact(peer, 1024)
            peer.shutdown(socket.SHUT_WR)
            flow.worker.join(3)
            with self.assertRaises(ConnectionError):
                flow.close()
            connect.assert_called_once()


if __name__ == '__main__':
    unittest.main()
