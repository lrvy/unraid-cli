<?php
declare(strict_types=1);
// Catalogue sweep: every registered action must answer. Reads must return
// data; writes, execs and external effects must produce a plan or refuse with
// a structured error. Nothing is applied.
//
// Environment: SWEEP_CLI, SWEEP_SERVER, SWEEP_TOKEN_FILE, SWEEP_OPENAPI,
// SWEEP_TARGETS (JSON: target_kind -> candidate array), SWEEP_OUT.

$cli = getenv('SWEEP_CLI') ?: '/usr/local/sbin/unraid-cli';
$server = getenv('SWEEP_SERVER') ?: 'https://127.0.0.1:9443';
$tokenFile = getenv('SWEEP_TOKEN_FILE') ?: '';
$oaPath = getenv('SWEEP_OPENAPI') ?: '/root/oa-full.json';
$outPath = getenv('SWEEP_OUT') ?: '/root/sweep-report.json';
$hints = json_decode(getenv('SWEEP_TARGETS') ?: '{}', true);
if (!is_array($hints)) {
    fwrite(STDERR, "SWEEP_TARGETS is not JSON\n");
    exit(2);
}
$oa = json_decode(file_get_contents($oaPath), true, 512, JSON_THROW_ON_ERROR);

$actions = [];
foreach ($oa['paths'] as $path => $ops) {
    foreach ($ops as $method => $op) {
        $xa = $op['x-action'] ?? null;
        if (!is_array($xa) || empty($xa['id'])) {
            continue;
        }
        $xa['method'] = strtoupper($method);
        $xa['path'] = $path;
        $actions[$xa['id']] = $xa;
    }
}
ksort($actions);

function default_for(string $name, array $spec): mixed
{
    $type = $spec['type'] ?? 'string';
    if ($type === 'boolean') {
        return true;
    }
    if ($type === 'array') {
        return [];
    }
    if ($type === 'number' || $type === 'integer') {
        return 1;
    }
    $pattern = $spec['pattern'] ?? '';
    if ($pattern === '^(yes|no)$') {
        return 'no';
    }
    if ($pattern === '^[0-9]+$') {
        return '1';
    }
    if (str_contains($name, 'confirm')) {
        return true;
    }
    return 'clisweep';
}

function run_cli(string $cli, string $server, string $tokenFile, array $argv): array
{
    $cmd = sprintf(
        'SSL_CERT_FILE=%s %s --json --server %s --token-file %s %s 2>&1',
        escapeshellarg(getenv('SSL_CERT_FILE') ?: ''),
        escapeshellarg($cli),
        escapeshellarg($server),
        escapeshellarg($tokenFile),
        implode(' ', array_map('escapeshellarg', $argv))
    );
    $out = [];
    $rc = 0;
    exec($cmd, $out, $rc);
    return [$rc, implode("\n", $out)];
}

function classify(int $rc, string $out): array
{
    $flat = trim($out);
    if ($rc === 0 && preg_match('/\{"?(id|values|action|items|md_state)/', preg_replace('/\s+/', '', $flat))) {
        return ['ok', ''];
    }
    if (str_contains($flat, 'input does not match action schema')) {
        return ['refused-input', 'schema or target'];
    }
    if (preg_match('/agent returned HTTP (\d{3})/', $flat, $m)) {
        $code = (int) $m[1];
        if ($code >= 500) {
            return ['http-' . $code, $flat];
        }
        return ['refused-' . $code, $flat];
    }
    if (str_contains($flat, 'unknown or unauthorized action')) {
        return ['hidden', $flat];
    }
    if ($rc === 0) {
        return ['ok', ''];
    }
    return ['error', $flat];
}

$results = [];
$summary = [];
foreach ($actions as $id => $a) {
    $effect = $a['effect'] ?? 'read';
    $kind = $a['target_kind'] ?? 'host';
    $props = $a['input_schema']['properties'] ?? [];
    $required = $a['input_schema']['required'] ?? [];
    $candidates = $hints[$kind] ?? ['host'];
    if (!is_array($candidates) || $candidates === []) {
        $candidates = ['host'];
    }
    $tries = array_key_exists('target', $props) ? $candidates : [null];
    $chosen = null;
    foreach ($tries as $target) {
        $input = [];
        foreach ($required as $field) {
            if ($field === 'target') {
                $input['target'] = $target ?? 'host';
                continue;
            }
            $input[$field] = default_for($field, $props[$field] ?? []);
        }
        if ($target !== null && !isset($input['target'])) {
            $input['target'] = $target;
        }
        $enc = json_encode((object) $input, JSON_UNESCAPED_SLASHES);
        $argv = ($effect === 'read')
            ? ['call', $id, '--input', $enc]
            : ['plan', $id, '--input', $enc];
        [$rc, $out] = run_cli($cli, $server, $tokenFile, $argv);
        [$status, $detail] = classify($rc, $out);
        $chosen = ['target' => $target, 'status' => $status, 'detail' => mb_substr($detail, 0, 220)];
        $isTargetProblem = $status === 'refused-input' && str_contains($detail, 'invalid storage targets');
        if (!in_array($status, ['refused-input', 'refused-422'], true) || !$isTargetProblem) {
            break;
        }
    }
    $results[$id] = ['effect' => $effect, 'kind' => $kind, 'result' => $chosen];
    $key = $effect . ':' . $chosen['status'];
    $summary[$key] = ($summary[$key] ?? 0) + 1;
}

$report = ['generated' => date('c'), 'actions' => count($results), 'summary' => $summary, 'results' => $results];
file_put_contents($outPath, json_encode($report, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES) . "\n");

ksort($summary);
echo "SWEEP actions=" . count($results) . "\n";
foreach ($summary as $k => $v) {
    echo "  $k = $v\n";
}
$bad = array_filter($results, fn ($r) => in_array($r['result']['status'], ['http-500', 'error'], true));
if ($bad) {
    echo "ERRORS:\n";
    foreach ($bad as $id => $r) {
        echo "  $id [{$r['result']['status']}] target=" . var_export($r['result']['target'], true) . ' :: ' . $r['result']['detail'] . "\n";
    }
    exit(1);
}
echo "SWEEP_OK\n";
