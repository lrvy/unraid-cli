<?php
// Run only against the unpacked settings handler in its isolated package root.
if (PHP_SAPI !== 'cli' || $argc !== 2) exit(2);
$handler = realpath($argv[1]);
if (!$handler || basename($handler) !== 'settings.php') exit(2);
require dirname($handler).'/access.php';
if (!unraidCliRootSession(['unraid_login'=>100,'unraid_user'=>'root'])
    || unraidCliRootSession(['unraid_user'=>'root'])
    || unraidCliRootSession(['unraid_login'=>100,'unraid_user'=>'reader'])
    || !unraidCliCsrf('fixture-proof','fixture-proof')
    || unraidCliCsrf('fixture-proof',null)
    || unraidCliCsrf('fixture-proof','other-proof')
    || unraidCliCsrf('','')) exit(1);
foreach (['GET' => 405, 'POST' => 403] as $method => $expected) {
    $fixture = '$_SERVER["REQUEST_METHOD"]=$argv[1]; register_shutdown_function(function(){echo "|",http_response_code();}); require $argv[2];';
    $proc = proc_open([PHP_BINARY, '-d', 'auto_prepend_file=', '-d', 'auto_append_file=', '-r', $fixture, '--', $method, $handler], [
        0=>['file','/dev/null','r'],1=>['pipe','w'],2=>['file','/dev/null','a']
    ], $pipes);
    $out = stream_get_contents($pipes[1]);
    fclose($pipes[1]);
    if (proc_close($proc) !== 0 || !str_ends_with($out, '|'.$expected)) exit(1);
}
echo "Anonymous requests rejected by the settings handler\n";
