-- hosted: khách chọn cổng trên trang của core. direct: ứng dụng tự dựng giao diện và chọn kênh.
-- Khoản trừ thẻ đã lưu nhận ra bằng card_id, để bản cũ còn chạy lúc nâng cấp vẫn ghi đúng.
ALTER TABLE payments ADD COLUMN flow text NOT NULL DEFAULT 'hosted' CHECK (flow IN ('hosted','direct'));

-- Cho nhúng trang thanh toán vào các tên miền đã khai trong return_origins.
ALTER TABLE merchants ADD COLUMN embed_enabled boolean NOT NULL DEFAULT false;

-- Link thanh toán tạo từ trang quản trị, không cần viết code.
CREATE TABLE payment_links (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    uid         text NOT NULL UNIQUE,
    title       text NOT NULL,
    amount      bigint NOT NULL DEFAULT 0 CHECK (amount >= 0), -- 0: khách tự nhập
    currency    text NOT NULL,
    account_ref text NOT NULL DEFAULT '',  -- mã khách hoặc mã đơn gắn sẵn
    ref_label   text NOT NULL DEFAULT '',  -- khác rỗng: hỏi khách và ghi vào account_ref
    credit      boolean NOT NULL DEFAULT false,
    once        boolean NOT NULL DEFAULT false, -- trả xong một lần là đóng
    enabled     boolean NOT NULL DEFAULT true,
    expires_at  timestamptz,
    created_by  text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (merchant_id, id),
    CHECK (NOT once OR (amount > 0 AND ref_label = '')),
    CHECK (account_ref = '' OR ref_label = '')
);
CREATE INDEX ON payment_links (merchant_id, id DESC);
ALTER TABLE payments ADD COLUMN link_id bigint;
ALTER TABLE payments ADD FOREIGN KEY (merchant_id, link_id) REFERENCES payment_links (merchant_id, id);
CREATE INDEX ON payments (link_id) WHERE link_id IS NOT NULL;
