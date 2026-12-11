<?php
declare(strict_types=1);
require_once __DIR__ . '/access.php';

header('Cache-Control: no-store, private');
header('Content-Type: application/json');
header('X-Content-Type-Options: nosniff');
header('Referrer-Policy: no-referrer');

function unraidCliFailure(int $status, string $message): never {
    http_response_code($status);
    echo json_encode(['error' => $message]);
    exit;
}

if (($_SERVER['REQUEST_METHOD'] ?? '') !== 'POST') {
    header('Allow: POST');
    unraidCliFailure(405, 'Use POST.');
}
// auth-request.php accepts sessions with unraid_login. Restrict these local
// management operations to the root identity from the same WebGUI session.
if (!str_starts_with(session_name(), 'unraid_') || !isset($_COOKIE[session_name()])) {
    unraidCliFailure(403, 'Administrator session required.');
}
if (session_status() !== PHP_SESSION_ACTIVE && !session_start()) {
    unraidCliFailure(403, 'Administrator session required.');
}
$admin = unraidCliRootSession($_SESSION);
session_write_close();
if (!$admin) unraidCliFailure(403, 'Administrator session required.');

// 7.4.1 local_prepend.php consumes and unsets csrf_token on every POST.
// Compare our separate request header with the current native token as well.
$native = @parse_ini_file('/var/local/emhttp/var.ini', false, INI_SCANNER_RAW);
$expected = $native['csrf_token'] ?? '';
$proof = $_SERVER['HTTP_X_UNRAID_CLI_CSRF'] ?? '';
if (!unraidCliCsrf($expected, $proof)) {
    unraidCliFailure(403, 'Invalid request token.');
}
$payload = $_POST['request'] ?? null;
if (!is_string($payload) || strlen($payload) > 65536) unraidCliFailure(422, 'Invalid request.');
// A fixed argv array bypasses the shell. No request arguments or issued
// credentials are written to stderr, process listings, session or flash.
$p = proc_open(['/usr/local/sbin/unraid-agent', 'webui'], [
    0 => ['pipe', 'r'], 1 => ['pipe', 'w'], 2 => ['file', '/dev/null', 'a']
], $pipes);
if (!is_resource($p)) unraidCliFailure(503, 'Agent administration unavailable.');
$written = fwrite($pipes[0], $payload);
fclose($pipes[0]);
$result = stream_get_contents($pipes[1], 1048576);
fclose($pipes[1]);
$status = proc_close($p);
if ($written !== strlen($payload) || $result === false) unraidCliFailure(503, 'Agent administration unavailable.');
if ($status !== 0) {
    $failure = json_decode($result, true);
    unraidCliFailure(422, is_string($failure['error'] ?? null) ? $failure['error'] : 'Settings request failed.');
}
if (!is_array(json_decode($result, true))) unraidCliFailure(503, 'Agent administration unavailable.');
echo $result;
