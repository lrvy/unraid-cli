#!/usr/bin/env python3
"""Reconcile the acceptance ledger with this build and its executed HTTP cases."""

import argparse
from collections import Counter, defaultdict
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys


ROOT = Path(__file__).resolve().parents[1]
LEDGER = ROOT / 'docs/ACCEPTANCE.md'
START = '<!-- current-catalog -->'
END = '<!-- /current-catalog -->'
DOMAINS = dict(storage='Storage', shares='Shares', docker='Docker', vm='Virtual machines',
               network='Networking', identity='Identity', software='Software',
               hardware='Hardware', system='System')
ROW = re.compile(r'^\| `([^ `]+)` \| (Handoff|Additional) \| [^|]+ \| '
                 r'(registered|negative-only|fixture-readback): \[([^]]+)\]\(([^)]+)\) \| .+ \|$')


def require(ok, message):
    if not ok:
        raise ValueError(message)


def read_catalog():
    spec = json.loads(subprocess.check_output(['go', 'run', './cmd/unraid-agent', '--openapi'],
                                              cwd=ROOT, timeout=180))
    actions = {}
    for path, ops in spec['paths'].items():
        if '/actions/' not in path:
            continue
        a = ops['post']['x-action']
        name = a['id']
        workflow, verb = name.rsplit('.', 1)
        require(path == f'/workflows/{workflow}/actions/{verb}', f'{name}: incorrect route {path}')
        require(name not in actions, f'duplicate offline action: {name}')
        require(a['effect'] in ('read', 'write', 'exec', 'external'), f'{name}: unknown effect')
        actions[name] = a['effect']
    require(actions, 'empty offline catalog')
    return len(spec['paths']), actions


def read_rows(ledger, actions, handoff):
    rows = {}
    for line in ledger.splitlines():
        if not re.match(r'^\| `[^`]+` \| (Handoff|Additional) \|', line):
            continue
        m = ROW.fullmatch(line)
        require(m, f'malformed action row: {line[:100]}')
        name, origin, tier, case, source = m.groups()
        require(name not in rows, f'duplicate ledger action: {name}')
        require((origin == 'Handoff') == (name in handoff), f'{name}: incorrect inventory origin')
        require(source.startswith('../internal/server/') and source.endswith('_test.go') and
                (LEDGER.parent / source).is_file(), f'{name}: missing server test source {source}')
        rows[name] = (tier, f'TestDomainActions/{name}' if case == 'domain case' else case)
    require(handoff <= rows.keys(), f'missing handoff rows: {sorted(handoff - rows.keys())}')
    require(rows.keys() == actions.keys(), 'ledger vs offline catalog: '
            f'missing={sorted(actions.keys() - rows.keys())}, extra={sorted(rows.keys() - actions.keys())}')
    return rows


def check_cases(rows, events):
    passed, requests, readbacks = set(), defaultdict(set), set()
    for event in events:
        case = event.get('Test')
        if event['Action'] == 'pass':
            passed.add(case)
        elif event['Action'] == 'output':
            # Only the ID and HTTP status are logged, never request bodies or tokens.
            match = re.search(r': ledger-request ([\w.]+) (\d{3})\s*$', event['Output'])
            if match:
                requests[case, match[1]].add(int(match[2]))
            match = re.search(r': ledger-readback ([\w.]+)\s*$', event['Output'])
            if match:
                readbacks.add((case, match[1]))
    for name, (tier, case) in rows.items():
        key = (case, name)
        require(case in passed, f'{name}: {case} missing, failed or skipped')
        require(requests[key], f'{case}: missing action request for {name}')
        if tier == 'negative-only':
            require(all(400 <= s < 500 for s in requests[key]), f'{case}: not negative-only: {name}')
        if tier == 'fixture-readback':
            require(200 in requests[key] and key in readbacks,
                    f'{case}: missing positive request or native readback assertion for {name}')
        else:
            require(key not in readbacks, f'{case}: unrecorded readback for {name}')


def run_cases(rows):
    # A timeout, unexpected HTTP response (including 5xx), or failed native
    # assertion in any case fails go test. Deliberate fault-injection cases
    # assert their exact error; their passing is not evidence of readback.
    proc = subprocess.run(['go', 'test', '-json', '-count=1', '-timeout=5m', './internal/server/'],
                          cwd=ROOT, stdout=subprocess.PIPE, text=True, timeout=420)
    events = [json.loads(line) for line in proc.stdout.splitlines()]
    if proc.returncode:
        for e in events:
            if e['Action'] == 'fail' or e.get('OutputType') in ('error', 'error-continue'):
                print(e.get('Output', e.get('Test', 'server tests failed')).rstrip(), file=sys.stderr)
        proc.check_returncode()
    check_cases(rows, events)


def summary(paths, actions, rows, handoff):
    digest = hashlib.sha256(''.join(i + '\n' for i in sorted(actions)).encode()).hexdigest()
    effects = Counter(actions.values())
    lines = [START, f'Offline OpenAPI: **{paths} paths, {len(actions)} unique action IDs** '
             f'({effects["read"]} read, {effects["write"]} write, {effects["exec"]} exec, '
             f'{effects["external"]} external). **{len(handoff)} handoff IDs, '
             f'{len(actions) - len(handoff)} additional IDs**; none missing.', '',
             f'SHA-256 of sorted IDs, LF after each: `{digest}`.', '',
             '| Domain | Registered | Handoff | Additional | HTTP cases passed | Fixture-readback | Negative-only | Registered, not attested |',
             '| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |']
    require(all(i.split('.')[0] in DOMAINS for i in actions), 'unknown domain in catalog')
    for domain, title in [*DOMAINS.items(), ('', '**All domains**')]:
        ids = [i for i in actions if not domain or i.split('.')[0] == domain]
        n = len(ids)
        h = len(handoff.intersection(ids))
        tiers = Counter(rows[i][0] for i in ids)
        lines.append(f'| {title} | {n} | {h} | {n - h} | {n} | {tiers["fixture-readback"]} | '
                     f'{tiers["negative-only"]} | {tiers["registered"]} |')
    return '\n'.join([*lines, END])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--write-summary', action='store_true', help='update only the generated counts and digest')
    args = parser.parse_args()
    ledger = LEDGER.read_text()
    inventory = (LEDGER.parent / 'INVENTORY.md').read_text()
    handoff = set(re.findall(r'^\| `([^ `]+)` \|', inventory, re.M))
    require(handoff, 'empty handoff inventory')
    paths, actions = read_catalog()
    rows = read_rows(ledger, actions, handoff)
    run_cases(rows)
    require(ledger.count(START) == ledger.count(END) == 1, 'missing or duplicate catalog summary')
    new = summary(paths, actions, rows, handoff)
    before, _, rest = ledger.partition(START)
    old, marker, after = rest.partition(END)
    require(marker, 'misplaced catalog summary')
    if args.write_summary:
        LEDGER.write_text(before + new + after)
    else:
        require(START + old + END == new, 'stale catalog summary; review rows and run with --write-summary')
    print(new.removeprefix(START + '\n').removesuffix('\n' + END))
    print('Ledger matches offline OpenAPI and executed server cases. Guest gate not run.')


if __name__ == '__main__':
    try:
        main()
    except (KeyError, ValueError, subprocess.SubprocessError) as err:
        sys.exit(f'acceptance ledger: {err}')
