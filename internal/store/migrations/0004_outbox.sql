ALTER TABLE merchants ADD COLUMN webhook_url text NOT NULL DEFAULT '';
ALTER TABLE merchants ADD COLUMN webhook_secret text NOT NULL DEFAULT ''; -- bản mã

-- Webhook gửi về hệ thống của merchant, ghi cùng transaction với thay đổi trạng thái.
CREATE TABLE outbox (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id     bigint NOT NULL REFERENCES merchants(id),
    transaction_id  bigint, -- null: tin gửi thử
    event_id        text NOT NULL UNIQUE,
    type            text NOT NULL,
    payload         text NOT NULL, -- giữ nguyên byte để chữ ký không đổi giữa các lần gửi
    attempts        int NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text NOT NULL DEFAULT '',
    delivered_at    timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (merchant_id, transaction_id) REFERENCES transactions (merchant_id, id)
);
CREATE INDEX outbox_due_idx ON outbox (next_attempt_at) WHERE delivered_at IS NULL;
CREATE INDEX ON outbox (merchant_id, id DESC);
CREATE INDEX ON outbox (transaction_id);
