-- Mỗi website kết nối là một dòng riêng: key riêng, webhook riêng, chỉ thấy thanh toán của chính nó.
CREATE TABLE connections (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id     bigint NOT NULL REFERENCES merchants(id),
    site            text NOT NULL, -- https://shop.example hoặc https://shop.example/cua-hang
    name            text NOT NULL,
    platform        text NOT NULL,
    webhook_url     text NOT NULL,
    webhook_secret  text NOT NULL, -- bản mã
    created_by      text NOT NULL,
    connected_at    timestamptz NOT NULL DEFAULT now(),
    disconnected_at timestamptz,
    UNIQUE (merchant_id, site), -- kết nối lại thì dùng tiếp dòng cũ, để đơn cũ vẫn thuộc website đó
    UNIQUE (merchant_id, id)
);
ALTER TABLE connections ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON connections USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text));

-- Mã dùng một lần, sống vài phút. Key chỉ được tạo khi máy chủ của website đổi mã, nên không có gì để lộ ở đây.
CREATE TABLE connect_codes (
    code_hash     bytea PRIMARY KEY,
    merchant_id   bigint NOT NULL REFERENCES merchants(id),
    site          text NOT NULL,
    name          text NOT NULL,
    platform      text NOT NULL,
    webhook_url   text NOT NULL,
    challenge     text NOT NULL,
    scopes        text[] NOT NULL,
    refund_limits jsonb NOT NULL DEFAULT '{}',
    created_by    text NOT NULL,
    user_id       bigint NOT NULL,
    expires_at    timestamptz NOT NULL
);
ALTER TABLE connect_codes ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON connect_codes USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text));

ALTER TABLE api_keys ADD COLUMN connection_id bigint, ADD FOREIGN KEY (merchant_id, connection_id) REFERENCES connections (merchant_id, id);
ALTER TABLE payments ADD COLUMN connection_id bigint, ADD FOREIGN KEY (merchant_id, connection_id) REFERENCES connections (merchant_id, id);
ALTER TABLE outbox ADD COLUMN connection_id bigint, ADD FOREIGN KEY (merchant_id, connection_id) REFERENCES connections (merchant_id, id);
CREATE INDEX api_keys_connection ON api_keys (connection_id) WHERE connection_id IS NOT NULL;
CREATE INDEX payments_connection ON payments (connection_id, id DESC) WHERE connection_id IS NOT NULL;
CREATE INDEX outbox_connection ON outbox (connection_id) WHERE connection_id IS NOT NULL;
