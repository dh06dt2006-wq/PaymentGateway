-- Sự cố do bộ giám sát ở tiến trình nền ghi lại. merchant_id rỗng: việc của cả hệ thống, người vận hành lo;
-- có merchant: việc của riêng merchant đó, ví dụ website của họ không nhận được tin.
CREATE TABLE incidents (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint REFERENCES merchants(id),
    kind        text NOT NULL,
    subject     text NOT NULL DEFAULT '', -- cổng, website hoặc kênh nào
    detail      text NOT NULL,
    started_at  timestamptz NOT NULL DEFAULT now(),
    seen_at     timestamptz NOT NULL DEFAULT now(), -- lần cuối còn thấy
    ended_at    timestamptz,
    mailed      boolean NOT NULL DEFAULT false
);
CREATE UNIQUE INDEX incidents_open ON incidents (merchant_id, kind, subject) NULLS NOT DISTINCT WHERE ended_at IS NULL;
CREATE INDEX incidents_recent ON incidents (merchant_id, started_at DESC);
ALTER TABLE incidents ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON incidents USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text));

-- Bộ giám sát mỗi phút chỉ xem giao dịch một giờ gần nhất.
CREATE INDEX transactions_recent ON transactions USING brin (created_at) WITH (pages_per_range = 16, autosummarize = on);
