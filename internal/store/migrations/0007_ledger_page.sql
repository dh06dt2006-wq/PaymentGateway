-- Trang lịch sử số dư liệt kê sổ cái của một merchant, mới nhất trước.
CREATE INDEX ON ledger_entries (merchant_id, id);
