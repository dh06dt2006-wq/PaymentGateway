<?php
namespace PaymentGateway;

/** Core từ chối, hoặc không gọi được core. */
class Error extends \RuntimeException
{
    /** @var int Mã HTTP; 0 là không nhận được câu trả lời. */
    public $status;

    /** @var string Mã cố định của core, ví dụ amount_out_of_range. */
    public $errorCode;

    public function __construct(string $message, int $status = 0, string $errorCode = '', ?\Throwable $previous = null)
    {
        parent::__construct($message, $status, $previous);
        $this->status = $status;
        $this->errorCode = $errorCode;
    }

    /** Không rõ core đã nhận hay chưa, hoặc core đang lỗi: gửi lại nguyên yêu cầu là an toàn. */
    public function isTemporary(): bool
    {
        return $this->status === 0 || $this->status === 429 || $this->status >= 500;
    }
}
