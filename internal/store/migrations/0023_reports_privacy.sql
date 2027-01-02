-- Báo cáo gộp theo ngày tiền về và ngày hoàn xong.
CREATE INDEX refunds_finished ON refunds (merchant_id, finished_at) WHERE status = 'succeeded';

-- Dữ liệu của người trả tiền: quá hạn hoặc khi khách yêu cầu thì ẩn danh, số tiền và mã giao dịch giữ nguyên.
ALTER TABLE merchants ADD COLUMN retention_days int NOT NULL DEFAULT 0 CHECK (retention_days = 0 OR retention_days >= 90); -- 0: giữ mãi
ALTER TABLE payments ADD COLUMN anonymized_at timestamptz;
CREATE INDEX payments_to_anonymize ON payments (merchant_id, created_at) WHERE anonymized_at IS NULL;
CREATE INDEX payments_account ON payments (merchant_id, account_ref) WHERE account_ref <> '';
CREATE INDEX webhook_events_created ON webhook_events (channel_id, created_at);
