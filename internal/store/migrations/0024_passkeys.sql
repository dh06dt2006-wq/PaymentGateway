-- Passkey của người quản trị. Có passkey thì mã 6 số không đăng nhập được nữa: trang giả xin được mã 6 số, không xin
-- được chữ ký của passkey. rp_id là tên miền của trang quản trị lúc thêm; đổi tên miền thì passkey cũ không tính.
CREATE TABLE passkeys (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id       bigint NOT NULL REFERENCES admin_users(id),
    rp_id         text NOT NULL,
    credential_id bytea NOT NULL UNIQUE,
    public_key    bytea NOT NULL, -- SPKI
    sign_count    bigint NOT NULL DEFAULT 0,
    name          text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_used_at  timestamptz
);
CREATE INDEX passkeys_user ON passkeys (user_id);
-- Câu đố đang chờ passkey ký, dùng một lần.
ALTER TABLE admin_sessions ADD COLUMN challenge bytea;
