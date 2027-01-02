-- Hoàn lại (một phần hoặc toàn bộ) một lần trừ số dư.
ALTER TABLE wallet_debits ADD COLUMN refunded_amount bigint NOT NULL DEFAULT 0;
ALTER TABLE wallet_debits ADD CONSTRAINT wallet_debits_refunded_check CHECK (refunded_amount BETWEEN 0 AND amount);

CREATE TABLE debit_refunds (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    api_key_id  bigint NOT NULL,
    debit_id    bigint NOT NULL,
    request_id  text NOT NULL,
    amount      bigint NOT NULL CHECK (amount > 0),
    description text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT debit_refunds_request_key UNIQUE (merchant_id, request_id),
    UNIQUE (merchant_id, id),
    FOREIGN KEY (merchant_id, api_key_id) REFERENCES api_keys (merchant_id, id),
    FOREIGN KEY (merchant_id, debit_id) REFERENCES wallet_debits (merchant_id, id)
);
CREATE INDEX ON debit_refunds (debit_id);

ALTER TABLE ledger_entries ADD COLUMN refund_id bigint UNIQUE;
ALTER TABLE ledger_entries ADD FOREIGN KEY (merchant_id, refund_id) REFERENCES debit_refunds (merchant_id, id);
ALTER TABLE ledger_entries DROP CONSTRAINT ledger_entries_source_check;
ALTER TABLE ledger_entries ADD CONSTRAINT ledger_entries_source_check CHECK (
    num_nonnulls(transaction_id, debit_id, refund_id) = 1 AND CASE WHEN debit_id IS NOT NULL THEN amount < 0 ELSE amount > 0 END);
