<?php

use Illuminate\Contracts\Console\Kernel;
use Pterodactyl\Models\Node;

require dirname(__DIR__, 2) . '/vendor/autoload.php';
$app = require dirname(__DIR__, 2) . '/bootstrap/app.php';
$app->make(Kernel::class)->bootstrap();
$node = Node::where('scheme', 'http')->where('fqdn', '127.0.0.2')->where('daemonListen', 8443)->sole();
echo $node->getJsonConfiguration(true);
