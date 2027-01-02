<?php
// Đo độ phủ từng dòng bằng phpdbg, có sẵn trong image PHP chính thức nên không phải cài thêm gì:
//   docker run --rm -v "$PWD:/w:ro" -w /w php:8.4-cli phpdbg -qrr scripts/php-coverage.php <bài thử .php> <file hoặc thư mục phải phủ hết>…
// Bài thử hỏng, hoặc còn dòng chưa chạy tới, thì thoát với mã khác 0.
[, $test] = $argv;
$want = [];
foreach (array_slice($argv, 2) as $path) {
    $files = is_dir($path) ? new RecursiveIteratorIterator(new RecursiveDirectoryIterator($path, FilesystemIterator::SKIP_DOTS)) : [new SplFileInfo($path)];
    foreach ($files as $f) {
        if ($f->getExtension() === 'php') {
            $want[] = $f->getRealPath();
        }
    }
}
register_shutdown_function(function () use ($want): void {
    $ran = phpdbg_end_oplog();
    if ((error_get_last()['type'] ?? 0) & (E_ERROR | E_PARSE | E_COMPILE_ERROR | E_CORE_ERROR) || defined('TEST_FAILED')) {
        exit(1);
    }
    $all = phpdbg_get_executable(['files' => $want]);
    $total = $missed = 0;
    foreach ($want as $file) {
        $source = file($file);
        if (!isset($all[$file])) {
            echo "$file chưa được nạp\n";
            $missed++;
            continue;
        }
        foreach (array_keys($all[$file]) as $line) {
            $text = trim($source[$line - 1]);
            if (preg_match('/^(}|\)|]|\);|];|}\);|}\)\);|<\?php|namespace .*|use .*|(final )?class .*|case .*:.*|exit;)$/', $text)) { // return ngầm ở ngoặc đóng; switch nhảy thẳng nên không đi qua case; chạy tới exit thì bài thử cũng hết, chỗ đó do bài thử trên WordPress thật lo
                continue;
            }
            $total++;
            if (!isset($ran[$file][$line])) {
                $missed++;
                echo substr($file, strlen(getcwd()) + 1), ":$line  $text\n";
            }
        }
    }
    printf("phủ %d/%d dòng\n", $total - $missed, $total);
    exit($missed ? 1 : 0);
});
phpdbg_start_oplog();
require $test;
