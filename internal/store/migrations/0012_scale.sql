-- Đếm lần đăng nhập và nhập mã sai trong database, để nhiều bản cùng chạy vẫn chung một giới hạn.
CREATE TABLE login_failures (
    key_hash   bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON login_failures (key_hash, created_at);
CREATE INDEX ON login_failures (created_at);
