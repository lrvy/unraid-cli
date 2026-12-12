<?php
// Run with the distribution PHP CLI on the isolated 7.4.1 guest. Pass its
// previously observed boot UUID. The result is --expected-job for run.py.
function stopFixture($message) {
    fwrite(STDERR, $message . "\n");
    exit(1);
}

$boot = $argv[1] ?? '';
if (PHP_SAPI !== 'cli' || !preg_match('/^[a-f0-9-]{36}$/D', $boot) ||
    !hash_equals(trim((string)@file_get_contents('/proc/sys/kernel/random/boot_id')), $boot)) {
    stopFixture('guest boot ID mismatch');
}
$release = @parse_ini_file('/etc/unraid-version');
if (($release['version'] ?? '') !== '7.4.1' || posix_geteuid() !== 0) {
    stopFixture('requires root on the isolated 7.4.1 guest');
}

$docroot = '/usr/local/emhttp';
$control = $docroot . '/plugins/dynamix/include/Control.php';
if (!is_readable($control) || !ini_get('short_open_tag')) {
    stopFixture('native file manager or short PHP tags unavailable');
}
foreach (['file.manager.active', 'file.manager.pid'] as $name) {
    $file = '/var/tmp/' . $name;
    if (file_exists($file) || is_link($file)) {
        stopFixture('another file-manager job is present');
    }
}
$queue = '/var/tmp/file.manager.jobs';
if (is_link($queue)) {
    stopFixture('unexpected queue link');
}
$knownSearch = ($argv[2] ?? "") === "--known-search";
$expected = array_slice($argv, $knownSearch ? 3 : 2);
if (count($expected) > 2 || count(array_filter($expected, static fn($v) => preg_match('/^[a-f0-9]{64}$/D', $v))) !== count($expected)) {
    stopFixture('invalid preceding job digests');
}
if (!file_exists($queue) && $expected) {
    stopFixture('expected preceding native jobs');
}
if (file_exists($queue)) {
    $s = lstat($queue);
    if (!is_file($queue) || $s['size'] > 16384 || $s['uid'] !== 0 || $s['nlink'] !== 1 || ($s['mode'] & 0022)) {
        stopFixture('native queue has other entries or ownership');
    }
    $current = file($queue, FILE_IGNORE_NEW_LINES);
    if (!is_array($current) || array_map(static fn($row) => hash('sha256', $row), $current) !== $expected) {
        stopFixture('native queue differs from the preceding fixtures');
    }
}
$nonce = 'cli-e2e-' . bin2hex(random_bytes(12));
$target = $knownSearch ? 'share.cfg' : $nonce;
$source = '/boot/config';
if (!is_dir($source)) {
    stopFixture('guest boot configuration unavailable');
}
$_SERVER['DOCUMENT_ROOT'] = $docroot;
$_POST = [
    'mode' => 'file',
    'action' => '15',
    'source' => $source,
    'target' => $target,
    'title' => $nonce,
    'task' => $nonce,
];
register_shutdown_function(static function () use ($queue, $nonce, $target, $source, $expected) {
    $rows = @file($queue, FILE_IGNORE_NEW_LINES);
    if (!is_array($rows) || count($rows) !== count($expected) + 1) {
        stopFixture('native queue has no unique fixture');
    }
    $last = array_pop($rows);
    if (array_map(static fn($row) => hash('sha256', $row), $rows) !== $expected) {
        stopFixture('preceding jobs changed');
    }
    $job = json_decode($last, true);
    if (($job['action'] ?? null) !== 15 || ($job['source'] ?? '') !== $source ||
        ($job['target'] ?? '') !== $target || ($job['task'] ?? '') !== $nonce) {
        stopFixture('native queue readback differs');
    }
    echo hash('sha256', $last), "\n";
});
umask(0022);
require $control;
