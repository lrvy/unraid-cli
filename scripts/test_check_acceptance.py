"""Negative controls for the ledger gate; no Agent or guest is required."""

import unittest

from check_acceptance import check_cases, read_rows


NAME = 'vm.vm.list'
CASE = 'TestDomainActions/' + NAME
ROW = (f'| `{NAME}` | Additional | native | fixture-readback: '
       '[domain case](../internal/server/domains_test.go) | Skipped |')


def event(action, case=CASE, output=''):
    return {'Action': action, 'Test': case, 'Output': output}


REQUEST = event('output', output=f'    fixture_test.go:1: ledger-request {NAME} 200\n')
READBACK = event('output', output=f'    domains_test.go:2: ledger-readback {NAME}\n')


class LedgerGateTest(unittest.TestCase):
    def test_exact_rows_and_origin(self):
        for ledger, catalog, handoff in [
            ('', {NAME: 'read'}, set()),                 # catalog-only ID
            (ROW, {}, set()),                            # ledger-only ID
            (ROW, {NAME: 'read'}, {NAME}),               # additional instead of handoff
            (ROW + '\n' + ROW, {NAME: 'read'}, set()),   # duplicate
        ]:
            with self.subTest(ledger=ledger, catalog=catalog, handoff=handoff):
                with self.assertRaises(ValueError):
                    read_rows(ledger, catalog, handoff)

    def test_fixture_success_needs_this_case_request_and_readback(self):
        rows = read_rows(ROW, {NAME: 'read'}, set())
        check_cases(rows, [REQUEST, READBACK, event('pass')])
        for events in (
            [],
            [REQUEST, event('pass')],                          # HTTP 200 alone
            [READBACK, event('pass')],                         # no action invocation
            [REQUEST, READBACK, event('skip')],
            [REQUEST, READBACK, event('pass', 'TestNeighbor')],
            [REQUEST, event('output', 'TestNeighbor', READBACK['Output']), event('pass')],
        ):
            with self.subTest(events=events):
                with self.assertRaises(ValueError):
                    check_cases(rows, events)


if __name__ == '__main__':
    unittest.main()
