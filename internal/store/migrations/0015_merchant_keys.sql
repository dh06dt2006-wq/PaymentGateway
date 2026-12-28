-- Mỗi merchant có một cặp khoá riêng: bí mật niêm phong bằng khoá công khai, khoá bí mật được bọc bằng
-- MASTER_KEYS hoặc KMS. Xem internal/secret/box.go.
CREATE TABLE merchant_keys (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    public_key  bytea NOT NULL,
    wrapped     text NOT NULL,
    active      boolean NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX merchant_keys_active ON merchant_keys (merchant_id) WHERE active;
CREATE INDEX merchant_keys_merchant ON merchant_keys (merchant_id);

-- Mỗi lần một tiến trình mở khoá của merchant. Khoá được nhớ 10 phút nên không phải mỗi yêu cầu một dòng.
CREATE TABLE key_opens (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    key_id      bigint NOT NULL,
    process     text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX key_opens_merchant ON key_opens (merchant_id, id DESC);
CREATE INDEX key_opens_created ON key_opens (created_at);

-- Trang quản trị chạy riêng không gọi được cổng, nên nhờ tiến trình worker làm hộ.
ALTER TABLE transactions ADD COLUMN sync_requested_at timestamptz;
CREATE INDEX transactions_sync_requested ON transactions (sync_requested_at) WHERE sync_requested_at IS NOT NULL;
ALTER TABLE recon_runs DROP CONSTRAINT recon_runs_status_check;
ALTER TABLE recon_runs ADD CONSTRAINT recon_runs_status_check CHECK (status IN ('draft','queued','running','done','failed'));
