-- Lớp ngăn cách merchant thứ hai, nằm trong database: câu lệnh quên điều kiện merchant_id cũng không đọc hay sửa
-- được dữ liệu của merchant khác. Phạm vi do internal/store/scope.go đặt trước khi giao kết nối: số hiệu merchant,
-- '*' cho việc của cả hệ thống, rỗng là không thấy gì. FORCE vì dịch vụ sở hữu các bảng này; tài khoản
-- superuser thì luôn bỏ qua, nên không được chạy dịch vụ bằng superuser.
DO $$
DECLARE t text;
BEGIN
    FOR t IN SELECT c.table_name FROM information_schema.columns c JOIN information_schema.tables b USING (table_schema, table_name)
        WHERE c.table_schema = current_schema() AND c.column_name = 'merchant_id' AND b.table_type = 'BASE TABLE' AND c.table_name <> 'audit_logs' LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY merchant_scope ON %I USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text))$p$, t);
    END LOOP;
END $$;

ALTER TABLE merchants ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON merchants USING (current_setting('pgw.merchant', true) IN ('*', id::text));

-- Ai cũng ghi được nhật ký cấp nền tảng (đăng nhập, đổi mật khẩu), nhưng chỉ việc của hệ thống đọc được.
ALTER TABLE audit_logs ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON audit_logs USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text))
    WITH CHECK (merchant_id IS NULL OR current_setting('pgw.merchant', true) IN ('*', merchant_id::text));

-- Bảng con không có merchant_id: theo dòng cha, mà dòng cha đã bị lọc.
ALTER TABLE transaction_events ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON transaction_events USING (current_setting('pgw.merchant', true) = '*' OR EXISTS (SELECT 1 FROM transactions t WHERE t.id = transaction_id));
ALTER TABLE webhook_events ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON webhook_events USING (current_setting('pgw.merchant', true) = '*' OR EXISTS (SELECT 1 FROM channels c WHERE c.id = channel_id));
ALTER TABLE api_nonces ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON api_nonces USING (current_setting('pgw.merchant', true) = '*' OR EXISTS (SELECT 1 FROM api_keys k WHERE k.id = api_key_id));
