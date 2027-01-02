-- Vài mốc của cả bản cài: mã thiết lập lần đầu, lần sao lưu, lần khôi phục.
CREATE TABLE system_state (
    key        text PRIMARY KEY,
    value      text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
