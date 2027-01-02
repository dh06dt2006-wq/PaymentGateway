-- Đóng cửa hàng: closing_at là lúc dữ liệu sẽ bị xoá, closed_at là lúc đã xoá xong.
ALTER TABLE merchants ADD COLUMN closing_at timestamptz;
ALTER TABLE merchants ADD COLUMN closed_at timestamptz;
ALTER TABLE merchants ADD COLUMN close_warned boolean NOT NULL DEFAULT false; -- đã báo là tới hạn mà còn việc dở
CREATE INDEX merchants_closing ON merchants (closing_at) WHERE closing_at IS NOT NULL AND closed_at IS NULL;
