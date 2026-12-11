<?php
// Private namespace fixture for the proprietary emhttpd changePorts receiver.
// The client emcmd, nginx generator, PHP-FPM and WebUI are the guest's binaries.
if (PHP_SAPI !== 'cli' || count($argv) !== 1 ||
    !is_file('/run/management-e2e/private-namespace') ||
    file_exists('/var/run/emhttpd.socket')) {
    exit(1);
}
umask(0077);

function applyManagement(string $body): bool {
    parse_str($body, $form);
    $state = parse_ini_file('/var/local/emhttp/var.ini', false, INI_SCANNER_RAW);
    if (!is_array($state) || ($form['changePorts'] ?? null) !== 'Apply' ||
        ($form['server_name'] ?? null) !== 'localhost' ||
        ($form['server_addr'] ?? null) !== '127.0.0.1' ||
        !hash_equals($state['csrf_token'], $form['csrf_token'] ?? '')) {
        return false;
    }
    unset($form['csrf_token'], $form['changePorts'], $form['server_addr'], $form['server_name']);
    $allowed = ['PORT' => ['18380', '18381'], 'PORTSSL' => ['18443', '18444', '18445'],
                'USE_SSL' => ['no', 'yes']];
    if (!$form) return false;
    foreach ($form as $key => $value) {
        if (!isset($allowed[$key]) || !in_array($value, $allowed[$key], true)) return false;
    }
    $ident = parse_ini_file('/boot/config/ident.cfg', false, INI_SCANNER_RAW);
    $config = '';
    foreach (array_replace($ident, $form) as $key => $value) {
        $config .= $key . '="' . $value . '"' . "\n";
    }
    $var = $config . 'csrf_token="' . $state['csrf_token'] . '"' . "\n";
    foreach (['/boot/config/ident.cfg' => $config, '/var/local/emhttp/var.ini' => $var] as $file => $text) {
        if (file_put_contents($file . '.new', $text) !== strlen($text) || !rename($file . '.new', $file)) {
            return false;
        }
    }
    // renew regenerates nginx.ini and the complete nginx WebUI configuration.
    // It only signals processes visible in this PID namespace.
    exec('/etc/rc.d/rc.nginx renew >/run/management-e2e/renew.log 2>&1', $out, $rc);
    return $rc === 0;
}

$socket = stream_socket_server('unix:///var/run/emhttpd.socket', $errno, $error);
if (!$socket) exit(1);
while ($conn = stream_socket_accept($socket, -1)) {
    stream_set_timeout($conn, 5);
    $valid = trim((string) fgets($conn, 1024)) === 'POST /update HTTP/1.1';
    $length = 0;
    for ($i = 0; $i < 24 && ($line = fgets($conn, 1024)) !== false; ++$i) {
        if ($line === "\r\n") break;
        if (preg_match('/^Content-Length: ([0-9]{1,4})\r\n$/i', $line, $m)) $length = (int) $m[1];
    }
    $body = '';
    while ($valid && $length > 0 && $length <= 1024 && strlen($body) < $length) {
        $chunk = fread($conn, $length - strlen($body));
        if ($chunk === false || $chunk === '') break;
        $body .= $chunk;
    }
    $ok = $valid && $length > 0 && strlen($body) === $length && applyManagement($body);
    $message = $ok ? '' : 'Private changePorts receiver rejected the request';
    fwrite($conn, 'HTTP/1.1 ' . ($ok ? '200 OK' : '400 Bad Request') . "\r\n" .
           'Connection: close' . "\r\n" . 'Content-Length: ' . strlen($message) . "\r\n\r\n" . $message);
    fclose($conn);
}
