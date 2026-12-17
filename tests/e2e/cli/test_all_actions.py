"""Exercise the guest smoke runner's exit status without starting an Agent."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


RUNNER = Path(__file__).with_name('all-actions.php')


class SmokeTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        cli = self.root / 'fake-cli'
        cli.write_text('''#!/bin/sh
case "$*" in
  *' call demo.read '*) ;;
  *' plan demo.write '*) ;;
  *) exit 1;;
esac
case "$PROBE" in
  json) echo '{"id":"sample"}';;
  malformed) echo 'not JSON';;
  hidden) echo 'unknown or unauthorized action' >&2; exit 2;;
  refused) echo 'input does not match action schema' >&2; exit 2;;
  hanging) exec sleep 30;;
  *) echo "agent returned HTTP $PROBE: input does not match action schema" >&2; exit 3;;
esac
''')
        cli.chmod(0o700)
        self.spec = self.root / 'offline.json'
        self.report = self.root / 'smoke.json'
        self.spec.write_text(json.dumps({'paths': {
            '/workflows/demo/actions/' + effect: {'post': {'x-action': {
                'id': 'demo.' + effect, 'effect': effect, 'target_kind': 'host', 'input_schema': {},
            }}} for effect in ('read', 'write')
        }}))
        self.env = dict(os.environ, SWEEP_CLI=str(cli), SWEEP_TOKEN_FILE='', SWEEP_OPENAPI=str(self.spec),
                        SWEEP_OUT=str(self.report), SWEEP_TIMEOUT='1', SWEEP_TARGETS='{}')

    def run_probe(self, mode):
        return subprocess.run(['php', str(RUNNER)], env=dict(self.env, PROBE=mode),
                              capture_output=True, text=True, timeout=10)

    def test_outcomes(self):
        for mode, read, write, rc in [
            ('json', 'read-response', 'plan-response', 0),
            ('hidden', 'hidden', 'hidden', 0),
            ('refused', 'refused-input', 'refused-input', 0),
            ('422', 'refused-422', 'refused-422', 0),
            ('502', 'http-502', 'http-502', 1),
            ('503', 'http-503', 'http-503', 1),
            ('504', 'timeout', 'timeout', 1),
            ('hanging', 'timeout', 'timeout', 1),
            ('malformed', 'error', 'error', 1),
        ]:
            with self.subTest(mode=mode):
                r = self.run_probe(mode)
                self.assertEqual(r.returncode, rc, r.stderr)
                self.assertEqual('SMOKE_OK' in r.stdout, rc == 0)
                report = json.loads(self.report.read_text())
                self.assertEqual(report['kind'], 'smoke')
                self.assertEqual(report['summary'], {'read:' + read: 1, 'write:' + write: 1})

    def test_missing_action_metadata(self):
        self.spec.write_text('{"paths":{"/workflows/demo/actions/read":{"post":{}}}}')
        self.assertNotEqual(self.run_probe('json').returncode, 0)
        self.assertFalse(self.report.exists())


if __name__ == '__main__':
    unittest.main()
