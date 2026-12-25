CREATE TABLE admin_users (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email             text NOT NULL UNIQUE CHECK (email = lower(email)),
    password_hash     bytea NOT NULL,
    is_platform_admin boolean NOT NULL DEFAULT false,
    enabled           boolean NOT NULL DEFAULT true,
    created_at        timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE admin_sessions (
    token_hash bytea PRIMARY KEY,
    user_id    bigint NOT NULL REFERENCES admin_users(id),
    expires_at timestamptz NOT NULL
);
CREATE INDEX ON admin_sessions (user_id);

CREATE TABLE merchant_users (
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    user_id     bigint NOT NULL REFERENCES admin_users(id),
    role        text NOT NULL CHECK (role IN ('viewer','operator','admin')),
    PRIMARY KEY (merchant_id, user_id)
);

CREATE TABLE audit_logs (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint REFERENCES merchants(id),
    user_id     bigint REFERENCES admin_users(id),
    actor       text NOT NULL,
    action      text NOT NULL,
    target      text NOT NULL,
    detail      text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON audit_logs (merchant_id, id DESC);
CREATE TRIGGER audit_append_only BEFORE UPDATE OR DELETE ON audit_logs
    FOR EACH ROW EXECUTE FUNCTION forbid_change();

-- Tiền tệ cổng báo khi lệch: không được duyệt cộng nếu khác tiền tệ giao dịch.
ALTER TABLE transactions ADD COLUMN paid_currency text NOT NULL DEFAULT '';
CREATE INDEX transactions_review_idx ON transactions (merchant_id) WHERE status = 'review';
CREATE INDEX ON ledger_entries (merchant_id, created_at);
