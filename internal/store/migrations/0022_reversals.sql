-- Hoàn tiền làm ở phía cổng (gateway) hoặc do người quản trị ghi lại (manual), và khiếu nại của chủ thẻ.
ALTER TABLE refunds ADD COLUMN origin text NOT NULL DEFAULT 'app' CHECK (origin IN ('app','gateway','manual'));
ALTER TABLE refunds ADD COLUMN credit_change bigint NOT NULL DEFAULT 0; -- lần đổi gần nhất: âm là phải thu lại của khách
CREATE UNIQUE INDEX refunds_outside ON refunds (transaction_id, provider_refund_id) WHERE origin = 'gateway';

-- Tổng credit phải thu lại của khách vì tiền đã được trả lại.
ALTER TABLE payments ADD COLUMN credit_returned bigint NOT NULL DEFAULT 0;
ALTER TABLE payments ADD CONSTRAINT payments_credit_returned_check CHECK (credit_returned BETWEEN 0 AND credit_amount);

CREATE TABLE disputes (
    id                  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id         bigint NOT NULL REFERENCES merchants(id),
    payment_id          bigint NOT NULL REFERENCES payments(id),
    transaction_id      bigint NOT NULL REFERENCES transactions(id),
    provider_dispute_id text NOT NULL,
    status              text NOT NULL CHECK (status IN ('inquiry','open','won','lost','closed')),
    amount              bigint NOT NULL,
    currency            text NOT NULL,
    reason              text NOT NULL DEFAULT '',
    respond_by          timestamptz,
    credit_change       bigint NOT NULL DEFAULT 0,
    seen_at             timestamptz NOT NULL, -- lúc bắt đầu hỏi cổng; câu trả lời cũ hơn không đè câu trả lời mới
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT disputes_provider_key UNIQUE (transaction_id, provider_dispute_id)
);
CREATE INDEX disputes_payment ON disputes (payment_id);
CREATE INDEX disputes_open ON disputes (merchant_id) WHERE status IN ('inquiry','open');
ALTER TABLE disputes ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON disputes USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text));

ALTER TABLE recon_items DROP CONSTRAINT recon_items_kind_check;
ALTER TABLE recon_items ADD CONSTRAINT recon_items_kind_check CHECK (kind IN ('amount_mismatch','status_mismatch','missing_provider','missing_local','duplicate','bad_row','unchecked','reversed'));
