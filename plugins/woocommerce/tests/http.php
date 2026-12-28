<?php
// Trình duyệt tối giản cho các bài thử: giữ cookie, không tự theo chuyển hướng.
$jar = tempnam(sys_get_temp_dir(), 'jar');

function http(string $method, string $url, $body = null, array $headers = []): array
{
    global $jar;
    $c = curl_init($url);
    curl_setopt_array($c, [CURLOPT_CUSTOMREQUEST => $method, CURLOPT_RETURNTRANSFER => true, CURLOPT_HEADER => true, CURLOPT_COOKIEJAR => $jar, CURLOPT_COOKIEFILE => $jar, CURLOPT_HTTPHEADER => $headers, CURLOPT_TIMEOUT => 30]);
    if ($body !== null) {
        curl_setopt($c, CURLOPT_POSTFIELDS, $body);
    }
    $r = curl_exec($c);
    if ($r === false) {
        throw new RuntimeException("$method $url: " . curl_error($c));
    }
    [$head, $text] = explode("\r\n\r\n", $r, 2) + [1 => ''];
    preg_match('/^location: (.*)$/mi', $head, $l);
    preg_match('/^nonce: (.*)$/mi', $head, $n);
    curl_close($c);
    return ['status' => (int) explode(' ', $head)[1], 'body' => $text, 'location' => trim($l[1] ?? ''), 'nonce' => trim($n[1] ?? '')];
}
function need(bool $ok, string $what, $detail = ''): void
{
    if (!$ok) {
        fwrite(STDERR, "HỎNG: $what\n" . (is_string($detail) ? $detail : json_encode($detail, JSON_UNESCAPED_UNICODE)) . "\n");
        exit(1);
    }
    echo "đạt   $what\n";
}
