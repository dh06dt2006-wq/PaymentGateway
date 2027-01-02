-- Thanh toán không qua ví: tiền vào thẳng tài khoản của merchant, dịch vụ chỉ báo kết quả.
-- Ví chỉ còn dùng khi merchant được bật rõ ràng; merchant đang dùng ví thì giữ nguyên.
ALTER TABLE merchants ADD COLUMN wallet_enabled boolean NOT NULL DEFAULT false;
UPDATE merchants m SET wallet_enabled = true WHERE EXISTS (SELECT 1 FROM transactions t WHERE t.merchant_id = m.id);
-- Origin được phép trong return_url, ví dụ https://shop.example
ALTER TABLE merchants ADD COLUMN return_origins text[] NOT NULL DEFAULT '{}';

-- Quy tắc đổi tiền thành credit. Sửa là tạo dòng mới, nên giao dịch cũ luôn tra lại được quy tắc đã dùng.
CREATE TABLE credit_rules (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    uid         text NOT NULL UNIQUE,
    currency    text NOT NULL,
    unit        text NOT NULL,
    config      jsonb NOT NULL,
    active      boolean NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (merchant_id, id)
);
CREATE UNIQUE INDEX credit_rules_one_active ON credit_rules (merchant_id, currency) WHERE active;

CREATE TABLE payments (
    id                  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id         bigint NOT NULL REFERENCES merchants(id),
    api_key_id          bigint, -- null: hệ thống tạo theo lịch
    uid                 text NOT NULL UNIQUE,
    request_id          text NOT NULL,
    request_hash        bytea NOT NULL,
    account_ref         text NOT NULL DEFAULT '',
    amount              bigint NOT NULL CHECK (amount > 0),
    currency            text NOT NULL,
    description         text NOT NULL DEFAULT '',
    return_url          text NOT NULL DEFAULT '',
    channel             text NOT NULL DEFAULT '', -- chỉ cho khách trả qua kênh này
    card_id             bigint,
    autopay_id          bigint,
    status              text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','paid','failed','expired','review')),
    failure_reason      text NOT NULL DEFAULT '',
    paid_transaction_id bigint,
    paid_at             timestamptz,
    duplicate_amount    bigint NOT NULL DEFAULT 0, -- khách trả thừa qua lần thử khác
    duplicate_resolved_at timestamptz,
    credit_amount       bigint NOT NULL DEFAULT 0 CHECK (credit_amount >= 0),
    credit_unit         text NOT NULL DEFAULT '',
    credit_rule_id      bigint,
    credit_acked_at     timestamptz,
    expires_at          timestamptz NOT NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    CHECK ((status = 'paid') = (paid_transaction_id IS NOT NULL)),
    CONSTRAINT payments_request_key UNIQUE (merchant_id, request_id),
    UNIQUE (merchant_id, id),
    FOREIGN KEY (merchant_id, api_key_id) REFERENCES api_keys (merchant_id, id),
    FOREIGN KEY (merchant_id, card_id) REFERENCES cards (merchant_id, id),
    FOREIGN KEY (merchant_id, autopay_id) REFERENCES autopays (merchant_id, id),
    FOREIGN KEY (merchant_id, credit_rule_id) REFERENCES credit_rules (merchant_id, id),
    FOREIGN KEY (merchant_id, paid_transaction_id) REFERENCES transactions (merchant_id, id)
);
CREATE INDEX ON payments (merchant_id, id DESC);
CREATE INDEX ON payments (expires_at) WHERE status = 'pending';
CREATE INDEX ON payments (merchant_id, paid_at) WHERE status = 'paid' AND credit_amount > 0 AND credit_acked_at IS NULL;

-- Mỗi giao dịch là một lần khách thử trả qua một kênh.
ALTER TABLE transactions ADD COLUMN payment_id bigint;
ALTER TABLE transactions ADD FOREIGN KEY (merchant_id, payment_id) REFERENCES payments (merchant_id, id);
CREATE INDEX ON transactions (payment_id) WHERE payment_id IS NOT NULL;
CREATE INDEX ON transactions (merchant_id, paid_at) WHERE status = 'paid';

ALTER TABLE autopays ADD COLUMN credit boolean NOT NULL DEFAULT false;
