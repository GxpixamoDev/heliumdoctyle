<?php

use Illuminate\Contracts\Console\Kernel;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Str;
use Pterodactyl\Models\{Allocation, Location, Nest, Node, User};
use Pterodactyl\Services\Eggs\Sharing\EggImporterService;
use Pterodactyl\Services\Nodes\NodeCreationService;
use Pterodactyl\Services\Users\UserCreationService;

require dirname(__DIR__, 2) . '/vendor/autoload.php';
$app = require dirname(__DIR__, 2) . '/bootstrap/app.php';
$app->make(Kernel::class)->bootstrap();

$node = DB::transaction(function () use ($argv) {
    if (!User::exists()) {
        $password = rtrim(stream_get_contents(STDIN), "\r\n");
        if (strlen($password) < 12 || !filter_var($argv[1], FILTER_VALIDATE_EMAIL)) {
            throw new RuntimeException('Provide an email and a password of at least 12 characters.');
        }
        app(UserCreationService::class)->handle(['username' => 'admin', 'email' => $argv[1], 'password' => $password,
            'name_first' => 'Panel', 'name_last' => 'Administrator', 'root_admin' => true]);
    }
    $location = Location::firstOrCreate(['short' => 'helium-local'], ['long' => 'Local Ubuntu VM']);
    $public = parse_url($argv[5], PHP_URL_SCHEME) === 'https';
    $host = $public ? parse_url($argv[5], PHP_URL_HOST) : '127.0.0.2';
    $node = Node::where('fqdn', $host)->where('daemonListen', 8443)->first()
        ?? app(NodeCreationService::class)->handle(['location_id' => $location->id, 'name' => 'Helium Native',
            'fqdn' => $host, 'scheme' => $public ? 'https' : 'http', 'behind_proxy' => $public, 'daemonListen' => 8443,
            'daemonBase' => '/var/lib/helium-data', 'memory' => (int) $argv[2], 'memory_overallocate' => 0,
            'disk' => (int) $argv[3], 'disk_overallocate' => 0, 'upload_size' => 100]);
    foreach (range(25565, 25568) as $port) {
        Allocation::firstOrCreate(['ip' => $argv[4], 'port' => $port, 'node_id' => $node->id]);
    }
    $nest = Nest::query()->where('name', 'Helium Native')->first()
        ?? Nest::forceCreate(['uuid' => (string) Str::uuid(), 'name' => 'Helium Native',
            'author' => 'helium@example.org', 'description' => 'Games installed and supervised directly on Linux.']);
    foreach (glob(__DIR__ . '/eggs/*.json') as $file) {
        $name = json_decode(file_get_contents($file), true, flags: JSON_THROW_ON_ERROR)['name'];
        if (!$nest->eggs()->where('name', $name)->exists()) {
            app(EggImporterService::class)->handle(new UploadedFile($file, basename($file), 'application/json', null, true), $nest->id);
        }
    }

    return $node;
});
echo $node->getJsonConfiguration(true);
