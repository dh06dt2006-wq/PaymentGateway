-- Khoá ngoại kép (merchant_id, id) để database tự chặn việc trỏ chéo merchant.

CREATE TABLE merchants (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    code       text NOT NULL UNIQUE,
    name       text NOT NULL,
    enabled    boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE api_keys (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    name        text NOT NULL,
    key_hash    bytea NOT NULL UNIQUE,
    created_at  timestamptz NOT NULL DEFAULT now(),
    revoked_at  timestamptz,
    UNIQUE (merchant_id, id)
);

CREATE TABLE channels (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    uid         text NOT NULL UNIQUE,
    code        text NOT NULL,
    provider    text NOT NULL,
    name        text NOT NULL,
    currency    text NOT NULL,
    enabled     boolean NOT NULL DEFAULT true,
    min_amount  bigint NOT NULL CHECK (min_amount > 0),
    max_amount  bigint NOT NULL,
    settings    jsonb NOT NULL DEFAULT '{}',
    secrets     jsonb NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CHECK (max_amount >= min_amount),
    UNIQUE (merchant_id, code),
    UNIQUE (merchant_id, id)
);

CREATE TABLE transactions (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id       bigint NOT NULL REFERENCES merchants(id),
    api_key_id        bigint NOT NULL,
    channel_id        bigint NOT NULL,
    ref               text NOT NULL,
    request_id        text NOT NULL,
    account_ref       text NOT NULL,
    amount            bigint NOT NULL CHECK (amount > 0),
    paid_amount       bigint,
    currency          text NOT NULL,
    description       text NOT NULL DEFAULT '',
    return_url        text NOT NULL DEFAULT '',
    status            text NOT NULL DEFAULT 'pending'
                      CHECK (status IN ('pending','paid','failed','expired','review')),
    failure_reason    text NOT NULL DEFAULT '',
    provider_order_id text NOT NULL DEFAULT '',
    provider_txn_id   text NOT NULL DEFAULT '',
    pay_url           text NOT NULL DEFAULT '',
    qr_data           text NOT NULL DEFAULT '',
    last_checked_at   timestamptz,
    expires_at        timestamptz NOT NULL,
    paid_at           timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT transactions_ref_key UNIQUE (ref),
    CONSTRAINT transactions_request_key UNIQUE (merchant_id, request_id),
    UNIQUE (merchant_id, id),
    FOREIGN KEY (merchant_id, api_key_id) REFERENCES api_keys (merchant_id, id),
    FOREIGN KEY (merchant_id, channel_id) REFERENCES channels (merchant_id, id)
);
CREATE INDEX transactions_list_idx ON transactions (merchant_id, id DESC);
CREATE INDEX transactions_account_idx ON transactions (merchant_id, account_ref, id DESC);
CREATE INDEX transactions_pending_idx ON transactions (created_at) WHERE status = 'pending';

CREATE TABLE transaction_events (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transaction_id bigint NOT NULL REFERENCES transactions(id),
    from_status    text NOT NULL,
    to_status      text NOT NULL,
    source         text NOT NULL,
    note           text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON transaction_events (transaction_id);

CREATE TABLE wallets (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    account_ref text NOT NULL,
    currency    text NOT NULL,
    balance     bigint NOT NULL DEFAULT 0 CHECK (balance >= 0),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (merchant_id, account_ref, currency),
    UNIQUE (merchant_id, id)
);

CREATE TABLE ledger_entries (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id    bigint NOT NULL,
    wallet_id      bigint NOT NULL,
    transaction_id bigint NOT NULL UNIQUE, -- chặn cuối: một giao dịch chỉ cộng một lần
    amount         bigint NOT NULL CHECK (amount > 0),
    balance_after  bigint NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (merchant_id, wallet_id) REFERENCES wallets (merchant_id, id),
    FOREIGN KEY (merchant_id, transaction_id) REFERENCES transactions (merchant_id, id)
);
CREATE INDEX ON ledger_entries (wallet_id, id);

CREATE TABLE webhook_events (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    channel_id bigint NOT NULL REFERENCES channels(id),
    ref        text NOT NULL DEFAULT '',
    payload    text NOT NULL,
    outcome    text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON webhook_events (ref) WHERE ref <> '';

CREATE FUNCTION forbid_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME;
END $$;
CREATE TRIGGER ledger_append_only BEFORE UPDATE OR DELETE ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER events_append_only BEFORE UPDATE OR DELETE ON transaction_events
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
