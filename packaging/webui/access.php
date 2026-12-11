<?php
declare(strict_types=1);

// 7.4.1 login.php stores both fields in the session after authentication.
function unraidCliRootSession(array $session): bool {
    return !empty($session['unraid_login']) && ($session['unraid_user'] ?? '') === 'root';
}

function unraidCliCsrf(mixed $expected, mixed $proof): bool {
    return is_string($expected) && $expected !== '' && is_string($proof) && hash_equals($expected, $proof);
}
