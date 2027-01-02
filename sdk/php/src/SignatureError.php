<?php
namespace PaymentGateway;

/** Webhook không phải do core gửi, đã bị sửa hoặc quá cũ. Hãy trả 401 và không đọc nội dung. */
class SignatureError extends \RuntimeException
{
}
