-- Quyền, chữ ký, hạn dùng và hạn mức của API key. Key cũ giữ nguyên quyền đang có.
ALTER TABLE api_keys ADD COLUMN scopes text[] NOT NULL DEFAULT '{}';
UPDATE api_keys SET scopes = '{checkout:create,payment:read,card:charge,wallet}';
ALTER TABLE api_keys ADD COLUMN key_id text UNIQUE;        -- chỉ key phải ký yêu cầu mới có
ALTER TABLE api_keys ADD COLUMN sign_secret text;          -- bản mã
ALTER TABLE api_keys ADD COLUMN allowed_ips text[] NOT NULL DEFAULT '{}';
ALTER TABLE api_keys ADD COLUMN daily_limits jsonb;        -- tổng tiền trừ thẻ mỗi ngày theo tiền tệ; null: key cũ, không giới hạn
ALTER TABLE api_keys ADD COLUMN expires_at timestamptz;
ALTER TABLE api_keys ADD COLUMN last_used_at timestamptz;
ALTER TABLE api_keys ADD CHECK ((key_id IS NULL) = (sign_secret IS NULL));

-- Chặn gửi lại một yêu cầu đã ký.
CREATE TABLE api_nonces (
    api_key_id bigint NOT NULL REFERENCES api_keys(id),
    nonce      text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (api_key_id, nonce)
);
CREATE INDEX ON api_nonces (created_at);

ALTER TABLE autopays ADD COLUMN api_key_id bigint;
ALTER TABLE autopays ADD FOREIGN KEY (merchant_id, api_key_id) REFERENCES api_keys (merchant_id, id);
CREATE INDEX ON payments (api_key_id, created_at) WHERE card_id IS NOT NULL;
CREATE INDEX ON transactions (api_key_id, created_at) WHERE card_id IS NOT NULL;

-- Đổi khoá ký webhook không gián đoạn: trong lúc chuyển tiếp ký bằng cả hai khoá.
ALTER TABLE merchants ADD COLUMN webhook_secret_old text NOT NULL DEFAULT '';
ALTER TABLE merchants ADD COLUMN webhook_secret_old_until timestamptz;
