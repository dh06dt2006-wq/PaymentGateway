-- Dịch vụ không còn giữ số dư. Các bảng wallets, ledger_entries, wallet_debits, debit_refunds được giữ nguyên
-- để tra lịch sử, không còn ai ghi vào.

-- Không còn số dư thì không còn ngưỡng để tự nạp.
UPDATE autopays SET status='cancelled', running=false WHERE type='threshold';

-- Merchant từng dùng số dư: trừ thẻ tiếp mà không cộng vào đâu là thu tiền của khách mà khách không nhận được gì.
-- Dừng lại để họ nối phần cộng credit ở phía mình rồi tự bật. Kỳ đang trừ dở cũng dừng, kẻo bị trừ lần nữa.
UPDATE autopays a SET status='paused', paused_reason='wallet_removed', running=false
    FROM merchants m WHERE m.id = a.merchant_id AND m.wallet_enabled AND a.status <> 'cancelled';

UPDATE merchants SET wallet_enabled=false WHERE wallet_enabled;
