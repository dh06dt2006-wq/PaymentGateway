-- Thu phí dùng app. Tiền phí là một khoản thanh toán bình thường vào merchant của người vận hành (BILLING_MERCHANT).
CREATE TABLE invoices (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id), -- bên mua gói
    plan_id     bigint NOT NULL REFERENCES plans(id),
    months      int NOT NULL CHECK (months > 0),
    price       bigint NOT NULL CHECK (price > 0), -- giá mỗi tháng lúc mua
    currency    text NOT NULL,
    payment_id  bigint NOT NULL UNIQUE REFERENCES payments(id),
    created_by  text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    paid_at     timestamptz, -- lúc gói được cộng thêm thời gian
    paid_until  timestamptz  -- hạn của gói sau khi cộng
);
CREATE INDEX invoices_merchant ON invoices (merchant_id, id DESC);
CREATE INDEX invoices_open ON invoices (payment_id) WHERE paid_at IS NULL;
ALTER TABLE invoices ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON invoices USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text));

ALTER TABLE merchants ADD COLUMN plan_price bigint NOT NULL DEFAULT 0;  -- giá mỗi tháng đã trả cho gói đang dùng; 0 nếu được cho
ALTER TABLE merchants ADD COLUMN plan_notice int NOT NULL DEFAULT 0;    -- đã nhắc hạn tới bước nào
