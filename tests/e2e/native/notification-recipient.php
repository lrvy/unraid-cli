<?php
// Loopback inbox for notification-receipt.sh. The native notify transport
// supplies the event. A status query cannot create or change a receipt.
declare(strict_types=1);

$store = getenv('A6_INBOX');
if (!$store || !is_dir($store)) {
    http_response_code(500);
    exit;
}
function respond(int $code, ?array $result = null): never {
    http_response_code($code);
    if ($result !== null) {
        header('Content-Type: application/json');
        echo json_encode($result, JSON_THROW_ON_ERROR);
    }
    exit;
}
function classify(string $store, string $reason): void {
    file_put_contents("$store/last-category", $reason, LOCK_EX);
}
function requireKey(string $store, string $name): void {
    $key = trim(file_get_contents("$store/$name.key"));
    if ($key === '' || !hash_equals($key, $_SERVER['HTTP_X_TEST_KEY'] ?? '')) {
        classify($store, isset($_SERVER['HTTP_X_TEST_KEY']) ? 'key-mismatch' : 'key-missing');
        respond(403);
    }
}
$path = $_SERVER['REQUEST_URI'] ?? '';
$method = $_SERVER['REQUEST_METHOD'] ?? '';
if ($path === '/health' && $method === 'GET') {
    respond(204);
}

$refPattern = 'unraid-agent-[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}';
if ($path === '/deliveries' && $method === 'POST') {
    requireKey($store, 'transport');
    $ref = $_POST['event'] ?? '';
    $description = $_POST['description'] ?? '';
    foreach ([
        'event-shape' => is_string($ref) && preg_match("~^$refPattern$~D", $ref),
        'subject' => ($_POST['subject'] ?? '') === 'Agent notification',
        'importance' => ($_POST['importance'] ?? '') === 'normal',
        'description' => is_string($description) && $description !== ''
    ] as $category => $matches) {
        if (!$matches) {
            classify($store, $category);
            respond(400);
        }
    }
    classify($store, 'correlated');
    file_put_contents("$store/arrivals", "$ref\n", FILE_APPEND | LOCK_EX);
    foreach (['pending', 'denied', 'confirmed'] as $status) {
        if (file_exists("$store/$status/$ref")) {
            respond(409);
        }
    }
    $accepted = file_put_contents("$store/pending/$ref", json_encode(
        ['ref' => $ref, 'description' => $description], JSON_THROW_ON_ERROR), LOCK_EX);
    respond($accepted === false ? 500 : 201);
}

if ($path === '/process-next' && $method === 'POST') {
    requireKey($store, 'operator');
    // The test can release processing, but cannot supply a ref or disposition.
    if (file_get_contents('php://input') !== '') {
        respond(400);
    }
    $pending = glob("$store/pending/*");
    if (!$pending || count($pending) !== 1) {
        respond(409);
    }
    $message = json_decode(file_get_contents($pending[0]), true, 8, JSON_THROW_ON_ERROR);
    $accept = trim(file_get_contents("$store/accepted-description"));
    $status = hash_equals($accept, $message['description']) ? 'confirmed' : 'denied';
    if (!rename($pending[0], "$store/$status/" . basename($pending[0]))) {
        respond(500);
    }
    respond(204);
}

if ($method === 'GET' && preg_match("~^/receipts/($refPattern)$~D", $path, $m)) {
    // The sender's operator token must never be forwarded to this recipient.
    if (isset($_SERVER['HTTP_AUTHORIZATION'])) {
        respond(403);
    }
    foreach (['pending', 'denied', 'confirmed'] as $status) {
        $file = "$store/$status/" . $m[1];
        if (is_file($file)) {
            $message = json_decode(file_get_contents($file), true, 8, JSON_THROW_ON_ERROR);
            if ($status === 'pending' && is_file("$store/conflicting-status")) {
                http_response_code(200);
                header('Content-Type: application/json');
                echo '{"ref":', json_encode($message['ref'], JSON_THROW_ON_ERROR),
                    ',"status":"pending","status":"confirmed"}';
                exit;
            }
            respond(200, ['ref' => $message['ref'], 'status' => $status]);
        }
    }
}
respond(404);
