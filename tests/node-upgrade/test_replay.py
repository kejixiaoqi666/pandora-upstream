"""模拟样例，不计入历史覆盖。运行 python3 tests/node-upgrade/test_replay.py。"""

from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


class ReplayTest(unittest.TestCase):
    def run_case(self, after, history='', active=0, gap=None):
        script = Path(__file__).with_name('replay.py').resolve()
        scratch = script.parents[2] / '.amp/in/orb-backup'
        scratch.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=scratch) as tmp:
            root = Path(tmp)
            (root / 'history.tsv').write_text(history)
            (root / 'active').write_text(f'STARTED={active}')
            (root / 'samples').mkdir()
            with (root / 'samples/h1.tsv').open('w') as f:
                for minute in range(61):
                    if minute == gap:
                        continue
                    for node in 'abcdef':
                        values = '1 2 20 100 300 1'
                        if node == 'a' and minute > 30:
                            values = after
                        print(3600 + minute * 60, node, *values.split(), sep='\t', file=f)
            result = subprocess.run([sys.executable, script, root], capture_output=True, text=True)
            self.assertEqual(result.returncode, 2)
            self.assertFalse(result.stderr)
            return result.stdout

    def test_soft(self):
        self.assertIn('仅现行复核 TCP 在线用户', self.run_case('1 2 0 0 300 1'))
        self.assertIn('仅现行复核 TCP', self.run_case('1 2 20 - 300 1'))
        self.assertIn('均未触发 1', self.run_case('1 2 10 50 0 1'))

    def test_hard(self):
        self.assertIn('两者复核 掉线', self.run_case('0 2 20 100 300 1'))
        self.assertIn('两者复核 在跑的节点', self.run_case('1 1 20 100 300 1'))

    def test_exclusions(self):
        for case in [dict(history='5300\t5200\n'), dict(active=6600), dict(gap=45)]:
            self.assertIn('模拟 0 轮', self.run_case('1 2 0 0 300 1', **case))


if __name__ == '__main__':
    unittest.main()
