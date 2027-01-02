-- Người vận hành nền tảng không còn mặc nhiên vào được mọi merchant. Muốn vào phải là thành viên, hoặc được
-- merchant cho vào hỗ trợ trong thời gian có hạn, và không bao giờ chạm được tới cấu hình cổng.
CREATE TABLE support_grants (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id bigint NOT NULL REFERENCES merchants(id),
    role        text NOT NULL CHECK (role IN ('viewer','operator')),
    granted_by  text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    revoked_at  timestamptz,
    CHECK (expires_at <= created_at + interval '7 days')
);
CREATE UNIQUE INDEX support_grants_one ON support_grants (merchant_id) WHERE revoked_at IS NULL;
ALTER TABLE support_grants ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY merchant_scope ON support_grants USING (current_setting('pgw.merchant', true) IN ('*', merchant_id::text));

-- Quyền đang có được giữ lại nhưng thành thấy được và gỡ được ở trang Thành viên, để không ai mất quyền vào cửa hàng của mình.
WITH added AS (
    INSERT INTO merchant_users (merchant_id, user_id, role)
    SELECT m.id, u.id, 'admin' FROM merchants m CROSS JOIN admin_users u WHERE u.is_platform_admin AND u.enabled
    ON CONFLICT (merchant_id, user_id) DO UPDATE SET role = 'admin' WHERE merchant_users.role <> 'admin'
    RETURNING merchant_id, user_id)
INSERT INTO audit_logs (merchant_id, actor, action, target, detail)
SELECT a.merchant_id, 'nâng cấp', 'member.set', u.email, 'admin; trước đây có quyền này vì là quản trị nền tảng' FROM added a JOIN admin_users u ON u.id = a.user_id;

-- Link tự đặt mật khẩu gửi qua email, để người vận hành không bao giờ biết mật khẩu của người khác.
CREATE TABLE password_links (
    user_id    bigint PRIMARY KEY REFERENCES admin_users(id),
    token_hash bytea NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL
);
