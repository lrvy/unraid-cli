<?php
declare(strict_types=1);
// Smoke probe only. Try synthetic inputs on each offline action; never apply
// a mutation. Even a valid read response or plan is not native readback.

$cli = getenv('SWEEP_CLI') ?: '/usr/local/sbin/unraid-cli';
$server = getenv('SWEEP_SERVER') ?: 'https://127.0.0.1:19443';
$tokenFile = getenv('SWEEP_TOKEN_FILE') ?: '';
$oaPath = getenv('SWEEP_OPENAPI') ?: '/root/oa-full.json';
$outPath = getenv('SWEEP_OUT') ?: '/root/sweep-report.json';
$timeout = filter_var(getenv('SWEEP_TIMEOUT') ?: '60', FILTER_VALIDATE_INT, [
    'options' => ['min_range' => 1, 'max_range' => 300],
]);
if ($timeout === false) {
    throw new RuntimeException('SWEEP_TIMEOUT must be 1..300 seconds per probe');
}
$hints = json_decode(getenv('SWEEP_TARGETS') ?: '{}', true, 512, JSON_THROW_ON_ERROR);
$oa = json_decode(file_get_contents($oaPath), true, 512, JSON_THROW_ON_ERROR);

$actions = [];
foreach ($oa['paths'] as $path => $ops) {
    if (!str_contains($path, '/actions/')) {
        continue;
    }
    $a = $ops['post']['x-action'] ?? [];
    $id = $a['id'] ?? '';
    if ($id === '' || isset($actions[$id]) || !in_array($a['effect'] ?? '', ['read', 'write', 'exec', 'external'], true)) {
        throw new RuntimeException("Invalid or duplicate action: $path");
    }
    $actions[$id] = $a;
}
if (!$actions) {
    throw new RuntimeException('Empty offline action set');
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

function classify(int $rc, string $out, string $effect): string
{
    if ($rc === 124 || $rc === 137) { // timeout(1), including its SIGKILL fallback
        return 'timeout';
    }
    if ($rc === 0) {
        if (!is_object(json_decode($out))) {
            return 'error';
        }
        return $effect === 'read' ? 'read-response' : 'plan-response';
    }
    // Inspect HTTP status before matching diagnostic text: a 502 with a
    // schema or authorization message is still a server error.
    if (preg_match('/agent returned HTTP (\d{3})\b/', $out, $m)) {
        $code = (int) $m[1];
        if ($code === 408 || $code === 504) {
            return 'timeout';
        }
        return $code >= 400 && $code < 500 ? 'refused-' . $code : 'http-' . $code;
    }
    if (preg_match('/timed?\s*out|deadline exceeded/i', $out)) {
        return 'timeout';
    }
    if ($rc === 2 && str_contains($out, 'input does not match action schema')) {
        return 'refused-input';
    }
    if ($rc === 2 && str_contains($out, 'unknown or unauthorized action')) {
        return 'hidden';
    }
    return 'error';
}

$results = [];
$summary = [];
$bad = [];
foreach ($actions as $id => $a) {
    $effect = $a['effect'];
    $kind = $a['target_kind'];
    $props = $a['input_schema']['properties'] ?? [];
    $input = [];
    foreach ($a['input_schema']['required'] ?? [] as $field) {
        $input[$field] = default_for($field, $props[$field] ?? []);
    }
    if (array_key_exists('target', $props)) {
        $input['target'] = $hints[$kind][0] ?? 'host';
    }
    $args = ['timeout', '-k', '2', (string) $timeout, $cli, '--json', '--server', $server,
        '--token-file', $tokenFile, $effect === 'read' ? 'call' : 'plan', $id, '--input',
        json_encode((object) $input, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES)];
    $lines = [];
    exec(implode(' ', array_map('escapeshellarg', $args)) . ' 2>&1', $lines, $rc);
    $status = classify($rc, implode("\n", $lines), $effect);
    // Do not persist arbitrary backend bodies, the token or even a successful read's data.
    $results[$id] = ['effect' => $effect, 'kind' => $kind, 'result' => ['status' => $status]];
    $key = $effect . ':' . $status;
    $summary[$key] = ($summary[$key] ?? 0) + 1;
    if ($status === 'timeout' || $status === 'error' || str_starts_with($status, 'http-')) {
        $bad[$id] = $status;
    }
}
ksort($summary);
$report = ['kind' => 'smoke', 'generated' => date('c'), 'actions' => count($results), 'summary' => $summary, 'results' => $results];
if (file_put_contents($outPath, json_encode($report, JSON_THROW_ON_ERROR | JSON_PRETTY_PRINT) . "\n") === false) {
    throw new RuntimeException('Could not save smoke report');
}
echo 'SMOKE actions=' . count($results) . "\n";
foreach ($summary as $k => $v) {
    echo "  $k = $v\n";
}
if ($bad) {
    foreach ($bad as $id => $status) {
        fwrite(STDERR, "  $id: $status\n");
    }
    exit(1);
}
echo "SMOKE_OK (no workflow readback claimed)\n";
