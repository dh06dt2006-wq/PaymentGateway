-- Thẻ đã lưu. Chỉ giữ mã tham chiếu của cổng và 4 số cuối, không bao giờ có số thẻ.
CREATE TABLE cards (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    channel_id  bigint NOT NULL,
    uid         text NOT NULL UNIQUE,
    account_ref text NOT NULL,
    status      text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','active','expired','removed')),
    return_url  text NOT NULL DEFAULT '',
    setup_url   text NOT NULL DEFAULT '',
    session_id  text NOT NULL DEFAULT '',
    customer_id text NOT NULL DEFAULT '',
    method_id   text NOT NULL DEFAULT '',
    brand       text NOT NULL DEFAULT '',
    last4       text NOT NULL DEFAULT '',
    exp_month   int NOT NULL DEFAULT 0,
    exp_year    int NOT NULL DEFAULT 0,
    detach_at   timestamptz, -- còn phải gỡ thẻ ở phía cổng
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (merchant_id, id),
    FOREIGN KEY (merchant_id, channel_id) REFERENCES channels (merchant_id, id)
);
CREATE INDEX ON cards (merchant_id, account_ref);
CREATE INDEX ON cards (detach_at) WHERE detach_at IS NOT NULL;

CREATE TABLE autopays (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id    bigint NOT NULL REFERENCES merchants(id),
    card_id        bigint NOT NULL,
    uid            text NOT NULL UNIQUE,
    request_id     text NOT NULL,
    account_ref    text NOT NULL,
    currency       text NOT NULL,
    type           text NOT NULL CHECK (type IN ('schedule','threshold')),
    amount         bigint NOT NULL CHECK (amount > 0),
    threshold      bigint NOT NULL DEFAULT 0,
    every          text NOT NULL DEFAULT '' CHECK (every IN ('','day','week','month')),
    start_at       timestamptz NOT NULL,
    max_per_day    int NOT NULL DEFAULT 0,
    status         text NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','cancelled')),
    paused_reason  text NOT NULL DEFAULT '',
    failures       int NOT NULL DEFAULT 0,
    next_run_at    timestamptz NOT NULL,
    -- Một lượt đang chạy: seq tạo thành request_id của giao dịch nên chạy lại không trừ tiền hai lần.
    seq            bigint NOT NULL DEFAULT 0,
    running        boolean NOT NULL DEFAULT false,
    check_at       timestamptz NOT NULL DEFAULT now(),
    created_at     timestamptz NOT NULL DEFAULT now(),
    CHECK ((type = 'threshold' AND threshold > 0 AND max_per_day > 0) OR (type = 'schedule' AND every <> '')),
    CONSTRAINT autopays_request_key UNIQUE (merchant_id, request_id),
    UNIQUE (merchant_id, id),
    FOREIGN KEY (merchant_id, card_id) REFERENCES cards (merchant_id, id)
);
-- Hai quy tắc theo ngưỡng cho một ví sẽ cùng trừ tiền một lúc.
CREATE UNIQUE INDEX autopays_one_threshold ON autopays (merchant_id, account_ref, currency) WHERE type = 'threshold' AND status <> 'cancelled';
CREATE INDEX ON autopays (next_run_at) WHERE status = 'active' AND NOT running;
CREATE INDEX ON autopays (check_at) WHERE running;

ALTER TABLE transactions ALTER COLUMN api_key_id DROP NOT NULL; -- null: hệ thống tự nạp
ALTER TABLE transactions ADD COLUMN card_id bigint;
ALTER TABLE transactions ADD COLUMN autopay_id bigint;
ALTER TABLE transactions ADD FOREIGN KEY (merchant_id, card_id) REFERENCES cards (merchant_id, id);
ALTER TABLE transactions ADD FOREIGN KEY (merchant_id, autopay_id) REFERENCES autopays (merchant_id, id);
CREATE INDEX ON transactions (autopay_id, created_at) WHERE autopay_id IS NOT NULL;

-- Trừ số dư.
CREATE TABLE wallet_debits (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    api_key_id  bigint NOT NULL,
    request_id  text NOT NULL,
    account_ref text NOT NULL,
    currency    text NOT NULL,
    amount      bigint NOT NULL CHECK (amount > 0),
    description text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT wallet_debits_request_key UNIQUE (merchant_id, request_id),
    UNIQUE (merchant_id, id),
    FOREIGN KEY (merchant_id, api_key_id) REFERENCES api_keys (merchant_id, id)
);
ALTER TABLE ledger_entries ALTER COLUMN transaction_id DROP NOT NULL;
ALTER TABLE ledger_entries ADD COLUMN debit_id bigint UNIQUE;
ALTER TABLE ledger_entries ADD FOREIGN KEY (merchant_id, debit_id) REFERENCES wallet_debits (merchant_id, id);
ALTER TABLE ledger_entries DROP CONSTRAINT ledger_entries_amount_check;
ALTER TABLE ledger_entries ADD CONSTRAINT ledger_entries_source_check CHECK (
    (transaction_id IS NOT NULL AND debit_id IS NULL AND amount > 0) OR (transaction_id IS NULL AND debit_id IS NOT NULL AND amount < 0));
