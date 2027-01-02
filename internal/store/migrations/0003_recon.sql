CREATE TABLE recon_runs (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id     bigint NOT NULL REFERENCES merchants(id),
    channel_id      bigint NOT NULL,
    source          text NOT NULL CHECK (source IN ('api','file')),
    trigger         text NOT NULL CHECK (trigger IN ('manual','daily')),
    status          text NOT NULL CHECK (status IN ('draft','running','done','failed')),
    period_from     timestamptz NOT NULL,
    period_to       timestamptz NOT NULL,
    created_by      text NOT NULL,
    error           text NOT NULL DEFAULT '',
    file_name       text NOT NULL DEFAULT '',
    file_data       bytea,
    matched         bigint NOT NULL DEFAULT 0, -- giao dịch khớp
    skipped         bigint NOT NULL DEFAULT 0, -- dòng không thành công trong file, không có gì để so
    local_amount    bigint NOT NULL DEFAULT 0,
    provider_amount bigint NOT NULL DEFAULT 0,
    heartbeat_at    timestamptz NOT NULL DEFAULT now(),
    created_at      timestamptz NOT NULL DEFAULT now(),
    finished_at     timestamptz,
    CHECK (period_to > period_from),
    UNIQUE (merchant_id, id),
    FOREIGN KEY (merchant_id, channel_id) REFERENCES channels (merchant_id, id)
);
CREATE INDEX ON recon_runs (merchant_id, id DESC);
-- Mỗi kênh chỉ chạy một lượt cùng lúc; mỗi ngày chỉ một lượt tự động không lỗi.
CREATE UNIQUE INDEX recon_one_running ON recon_runs (channel_id) WHERE status = 'running';
CREATE UNIQUE INDEX recon_daily_once ON recon_runs (channel_id, period_from, period_to) WHERE trigger = 'daily' AND status <> 'failed';

-- Chỉ lưu dòng chênh lệch.
CREATE TABLE recon_items (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id     bigint NOT NULL,
    run_id          bigint NOT NULL,
    transaction_id  bigint,
    kind            text NOT NULL CHECK (kind IN ('amount_mismatch','status_mismatch','missing_provider',
                    'missing_local','duplicate','bad_row','unchecked')),
    line            int NOT NULL DEFAULT 0,
    ref             text NOT NULL DEFAULT '',
    provider_ref    text NOT NULL DEFAULT '',
    local_status    text NOT NULL DEFAULT '',
    local_amount    bigint,
    provider_status text NOT NULL DEFAULT '',
    provider_amount bigint,
    note            text NOT NULL DEFAULT '',
    resolved_at     timestamptz,
    resolved_by     text NOT NULL DEFAULT '',
    resolved_note   text NOT NULL DEFAULT '',
    FOREIGN KEY (merchant_id, run_id) REFERENCES recon_runs (merchant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (merchant_id, transaction_id) REFERENCES transactions (merchant_id, id)
);
CREATE INDEX ON recon_items (run_id, id);

CREATE INDEX transactions_recon_idx ON transactions (channel_id, (coalesce(paid_at, created_at)));
CREATE INDEX transactions_provider_txn_idx ON transactions (channel_id, provider_txn_id) WHERE provider_txn_id <> '';
