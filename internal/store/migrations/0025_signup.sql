-- Gói dịch vụ và hạn mức. Số tiền tính theo từng loại tiền: {} là không giới hạn, đã khai mà thiếu một loại tiền thì
-- loại đó không thu được. Gói trial áp cho merchant chưa duyệt, gói free áp khi gói đã trả tiền hết hạn.
CREATE TABLE plans (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    code             text NOT NULL UNIQUE,
    name             text NOT NULL,
    price            bigint NOT NULL DEFAULT 0 CHECK (price >= 0), -- mỗi tháng
    currency         text NOT NULL DEFAULT 'VND',
    max_amount       jsonb NOT NULL DEFAULT '{}', -- mỗi khoản
    daily_amount     jsonb NOT NULL DEFAULT '{}',
    monthly_payments int NOT NULL DEFAULT 0 CHECK (monthly_payments >= 0), -- 0: không giới hạn
    active           boolean NOT NULL DEFAULT true, -- còn cho mua
    created_at       timestamptz NOT NULL DEFAULT now()
);
INSERT INTO plans (code, name, max_amount, daily_amount, monthly_payments) VALUES
    ('trial', 'Chờ duyệt', '{"VND":2000000,"USD":8000}', '{"VND":10000000,"USD":40000}', 100),
    ('free', 'Miễn phí', '{"VND":10000000,"USD":40000}', '{"VND":50000000,"USD":200000}', 300);

-- Merchant đang có do người vận hành tạo nên coi như đã duyệt và không thuộc gói nào, tức là không có hạn mức.
ALTER TABLE merchants ADD COLUMN approved_at timestamptz DEFAULT now();
ALTER TABLE merchants ADD COLUMN plan_id bigint REFERENCES plans(id);
ALTER TABLE merchants ADD COLUMN plan_until timestamptz; -- null: không hết hạn
ALTER TABLE merchants ADD COLUMN website text NOT NULL DEFAULT '';
ALTER TABLE merchants ADD COLUMN terms_url text NOT NULL DEFAULT '';
ALTER TABLE merchants ADD COLUMN terms_accepted_at timestamptz;
ALTER TABLE merchants ADD COLUMN review_note text NOT NULL DEFAULT '';
ALTER TABLE merchants ADD COLUMN review_requested_at timestamptz;
CREATE INDEX payments_usage ON payments (merchant_id, created_at) WHERE status IN ('pending','paid','review');

-- Đơn đăng ký chờ xác minh email. Dùng xong thì bỏ email, giữ lại dấu vết hộp thư để một người không mở hàng loạt.
CREATE TABLE signups (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    mailbox    bytea NOT NULL, -- băm của địa chỉ đã bỏ phần +nhãn và dấu chấm
    email      text NOT NULL,
    shop       text NOT NULL,
    website    text NOT NULL,
    terms_url  text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    used_at    timestamptz
);
CREATE INDEX signups_mailbox ON signups (mailbox);
CREATE INDEX signups_created ON signups (created_at);

-- Khách báo cửa hàng chưa duyệt có dấu hiệu lừa đảo.
CREATE TABLE abuse_reports (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    payment_id  bigint NOT NULL UNIQUE REFERENCES payments(id),
    reporter    bytea NOT NULL, -- băm của địa chỉ IP
    note        text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX abuse_reports_merchant ON abuse_reports (merchant_id, created_at);
ALTER TABLE abuse_reports ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON abuse_reports USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text));
