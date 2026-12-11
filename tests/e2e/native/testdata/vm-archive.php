<?php
// Loopback-only test origin inside the installed guest's isolated network namespace.
if (!preg_match('~^/var/tmp/unraid-cli-build/vm-sandbox\.[a-zA-Z0-9]{8}/attempt\.[a-zA-Z0-9]{8}$~D', $argv[1]) || !chdir($argv[1]) || getcwd() !== $argv[1]) exit(1);
$ctx = stream_context_create(['ssl' => ['local_cert' => '/tmp/vm-origin.crt', 'local_pk' => '/tmp/vm-origin.key']]);
$server = stream_socket_server('tls://127.0.0.1:443', $errno, $error, STREAM_SERVER_BIND | STREAM_SERVER_LISTEN, $ctx);
if (!$server) exit(1);
while (true) {
    $client = @stream_socket_accept($server, 60);
    if (!$client) continue;
    $line = fgets($client);
    file_put_contents("origin-paths", trim($line)."\n", FILE_APPEND);
    while (($header = fgets($client)) !== false && trim($header) !== '') {}
    if ($line !== "GET /groups/virt/virtio-win/direct-downloads/archive-virtio/virtio-win-0.0.0-3/virtio-win-0.0.0.iso HTTP/1.1\r\n") {
        fwrite($client, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n");
        fclose($client);
        continue;
    }
    file_put_contents('origin-requests', "accepted\n", FILE_APPEND);
    $data = file_get_contents('origin.iso');
    fwrite($client, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: ".strlen($data)."\r\n\r\n".substr($data, 0, 2048));
    fflush($client);
    $until = microtime(true) + 40;
    while (file_exists('origin-hold') && microtime(true) < $until) usleep(20000);
    @fwrite($client, substr($data, 2048));
    fclose($client);
}
