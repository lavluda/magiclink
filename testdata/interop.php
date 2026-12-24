<?php

// Usage: php interop.php vectors|open <vendor/autoload.php> [signed action]
// "vectors" writes php_vectors.json, "open" prints an action that Go signed.
require $argv[2];

use Illuminate\Auth\GenericUser;
use Illuminate\Config\Repository;
use Illuminate\Container\Container;
use MagicLink\Actions\LoginAction;
use MagicLink\Security\Serializable\Serializable;

// The dummy key of the tests: the bytes 0 to 31.
$key = implode('', array_map('chr', range(0, 31)));
Container::setInstance(new Container);
$use = fn (string $key) => Container::getInstance()->instance('config', new Repository(['app' => ['key' => $key]]));
$use('base64:'.base64_encode($key));

if ($argv[1] === 'open') {
    echo Serializable::unserialize($argv[3]);
    exit;
}

$login = new LoginAction(new GenericUser(['id' => 42]), null, 'web');
$vectors = [
    ['type' => LoginAction::class, 'value' => serialize($login), 'signed' => Serializable::serialize($login)],
    ['type' => 'string', 'value' => 'a/b "héllo" <&>', 'signed' => Serializable::serialize('a/b "héllo" <&>')],
    ['type' => 'array', 'value' => '{"id":42}', 'signed' => Serializable::serialize(['id' => 42])],
];
echo json_encode($vectors, JSON_PRETTY_PRINT | JSON_THROW_ON_ERROR), "\n";
