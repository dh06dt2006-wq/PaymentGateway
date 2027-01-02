<?php
// Máy chủ cho bài thử: trả lại đúng những gì nhận được.
if (substr($_SERVER['REQUEST_URI'], -3) === '/di') {
    http_response_code(302);
    header('Location: /api/v1/payments/toi');
    return;
}
echo json_encode(['method' => $_SERVER['REQUEST_METHOD'], 'uri' => $_SERVER['REQUEST_URI'], 'body' => file_get_contents('php://input'),
    'signature' => $_SERVER['HTTP_X_SIGNATURE'], 'timestamp' => $_SERVER['HTTP_X_TIMESTAMP'], 'nonce' => $_SERVER['HTTP_X_NONCE']]);
