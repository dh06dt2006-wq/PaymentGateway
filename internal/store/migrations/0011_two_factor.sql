-- Xác thực hai bước bắt buộc cho người quản trị.
ALTER TABLE admin_users ADD COLUMN totp_secret text NOT NULL DEFAULT '';      -- bản mã
ALTER TABLE admin_users ADD COLUMN totp_enabled boolean NOT NULL DEFAULT false;
ALTER TABLE admin_users ADD COLUMN totp_last_step bigint NOT NULL DEFAULT 0;  -- mỗi mã chỉ dùng một lần
CREATE TABLE recovery_codes (
    user_id   bigint NOT NULL REFERENCES admin_users(id),
    code_hash bytea NOT NULL,
    PRIMARY KEY (user_id, code_hash)
);
-- null: mới qua mật khẩu. Phiên cũ phải thiết lập hoặc nhập mã ở lần mở trang kế tiếp.
ALTER TABLE admin_sessions ADD COLUMN confirmed_at timestamptz;

-- Email báo thay đổi nhạy cảm, ghi cùng transaction với thay đổi.
CREATE TABLE mails (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recipient       text NOT NULL,
    subject         text NOT NULL,
    body            text NOT NULL,
    attempts        int NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON mails (next_attempt_at);
