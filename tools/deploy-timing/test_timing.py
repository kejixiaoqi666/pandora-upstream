import io
import unittest
from unittest.mock import patch

import timing


class TimingTest(unittest.TestCase):
    def setUp(self):
        self.dev = dict(event='push', head_sha='a', head_branch='dev', workflow_id=1,
                        id=2, conclusion='success', updated_at='2026-01-01T00:01:00Z')
        self.release = dict(self.dev, head_branch='v1.2.3', path='.github/workflows/release.yml',
                            created_at='2026-01-01T00:02:00Z', updated_at='2026-01-01T00:05:00Z')

    @patch('sys.argv', ['timing.py', '-n', '1'])
    @patch('sys.stdout', new_callable=io.StringIO)
    @patch('timing.subprocess.check_output')
    @patch('timing.api')
    def test_report(self, api, git, output):
        subject = f"面板回执 {'a'*40} pandora-upgrade-20260101T000600Z ok"
        remote = ''.join(f't{i} refs/tags/prod/v1.2.{i}\na refs/tags/prod/v1.2.{i}^{{}}\n'
                         f'a refs/tags/v1.2.{i}\n' for i in (4, 3, 2, 1))
        git.side_effect = [remote + 'f refs/tags/prod-failed/v1.2.4\n',
                           f't3\t1767226560\t{subject}\nt2\t1767226500\t{subject}\nt1\t1767226600\t补录\n']
        runs = [self.release, self.dev, dict(self.dev, id=1, conclusion='failure'),
                dict(self.dev, event='workflow_dispatch', id=3, conclusion='failure'),
                dict(self.release, head_branch='v1.2.2'), dict(self.dev, head_sha='b', id=4),
                dict(self.dev, workflow_id=2, updated_at='2026-01-01T00:01:30Z')]
        api.return_value = dict(total_count=len(runs), workflow_runs=runs)
        timing.main()
        api.assert_called_once_with('actions/runs?head_sha=a&event=push&per_page=100')
        self.assertIn('v1.2.3\ta\t30\t180\t60\t600\t270\t870\t未知', output.getvalue())
        self.assertIn('CI绿→首次ready\t未知\t未知\t未知\t1', output.getvalue())

    def test_unusable_ci(self):
        for dev in ([], [dict(self.dev, conclusion='skipped')],
                    [self.dev, dict(self.dev, id=3, conclusion='failure')],
                    [dict(self.dev, updated_at='2026-01-01T00:03:00Z')]):
            runs = dev + [self.release]
            with patch('timing.api', return_value=dict(total_count=len(runs), workflow_runs=runs)):
                result = timing.actions('a', 'v1.2.3')
                self.assertNotIn('CI绿', result)
                self.assertIn('Release完成', result)

    def test_stats(self):
        self.assertIsNone(timing.duration(1, 0))
        self.assertEqual(timing.summary([900, 901, None]), '900.5\t901\t1/2 (50.0%)\t1')
        self.assertEqual(timing.summary(list(range(1, 21))), '10.5\t19\t20/20 (100.0%)\t0')
