-- Hoàn tiền cho khách qua chính cổng đã thu. Mỗi dòng chỉ được gửi sang cổng một lần (sent_at); mất phản hồi thì
-- hỏi lại cổng chứ không gửi lại.
CREATE TABLE refunds (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id        bigint NOT NULL REFERENCES merchants(id),
    payment_id         bigint NOT NULL REFERENCES payments(id),
    transaction_id     bigint NOT NULL REFERENCES transactions(id),
    api_key_id         bigint REFERENCES api_keys(id),
    ref                text NOT NULL UNIQUE,
    request_id         text NOT NULL,
    amount             bigint NOT NULL CHECK (amount > 0),
    currency           text NOT NULL,
    reason             text NOT NULL DEFAULT '',
    created_by         text NOT NULL,
    status             text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','succeeded','failed')),
    failure_reason     text NOT NULL DEFAULT '',
    provider_refund_id text NOT NULL DEFAULT '',
    note               text NOT NULL DEFAULT '',
    created_at         timestamptz NOT NULL DEFAULT now(),
    sent_at            timestamptz,
    next_check_at      timestamptz NOT NULL DEFAULT now(),
    finished_at        timestamptz,
    CONSTRAINT refunds_request_key UNIQUE (merchant_id, request_id),
    CHECK ((status = 'pending') = (finished_at IS NULL))
);
CREATE INDEX refunds_transaction ON refunds (transaction_id);
CREATE INDEX refunds_payment ON refunds (payment_id);
CREATE INDEX refunds_key ON refunds (api_key_id, created_at) WHERE api_key_id IS NOT NULL;
CREATE INDEX refunds_due ON refunds (next_check_at) WHERE status = 'pending';
ALTER TABLE refunds ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON refunds USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text));

-- Tổng tiền key được hoàn mỗi ngày theo tiền tệ; bắt buộc với key có quyền payment:refund.
ALTER TABLE api_keys ADD COLUMN refund_limits jsonb NOT NULL DEFAULT '{}';
