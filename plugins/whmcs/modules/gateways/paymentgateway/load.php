<?php
defined('WHMCS') || die('This file cannot be accessed directly');

foreach (['Error', 'SignatureError', 'Money', 'Webhook', 'Client'] as $class) {
    require_once __DIR__ . "/sdk/$class.php";
}
require_once __DIR__ . '/Gateway.php';
