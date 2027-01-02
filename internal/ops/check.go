package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

type Level int

const (
	OK Level = iota
	Warn
	Bad
)

// Result là kết quả một mục kiểm tra. Detail nói phải làm gì nếu chưa đạt.
type Result struct {
	Level        Level
	Name, Detail string
}

func (r Result) Mark() string { return [...]string{"Đạt", "Chú ý", "Hỏng"}[r.Level] }

type Checker struct {
	DB     *pgxpool.Pool
	Cfg    config.Config
	Svc    *payment.Service
	Client *http.Client // nil: mặc định
}

type report struct{ rs []Result }

func (r *report) add(l Level, name, format string, args ...any) {
	r.rs = append(r.rs, Result{l, name, fmt.Sprintf(format, args...)})
}

// Run kiểm tra cấu hình, database và đường mạng của bản cài. Không sửa gì.
func (c Checker) Run(ctx context.Context) []Result {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var r report
	c.config(&r)
	if !c.database(ctx, &r) {
		return r.rs
	}
	c.data(ctx, &r)
	c.network(ctx, &r)
	return r.rs
}

func (c Checker) config(r *report) {
	if c.Cfg.Production {
		r.add(OK, "Chế độ chạy", "Production")
	} else {
		r.add(Warn, "Chế độ chạy", "Đang ở chế độ thử. Khi nhận tiền thật, đặt APP_ENV=production để bắt buộc HTTPS và cấm địa chỉ thử của cổng.")
	}
	if c.Cfg.EnableMock {
		r.add(Warn, "Cổng giả lập", "Đang bật: ai cũng tự bấm trả tiền được. Bỏ ENABLE_MOCK trước khi bán hàng.")
	}
	if c.Cfg.AllowPrivateWebhooks {
		r.add(Warn, "Webhook nội bộ", "WEBHOOK_ALLOW_PRIVATE đang bật: người cấu hình webhook gửi được tin tới máy trong mạng nội bộ. Chỉ bật khi ứng dụng của bạn nằm trong mạng đó.")
	}
	if len(c.Cfg.TrustedProxies) == 0 && strings.HasPrefix(c.Cfg.PublicURL, "https://") {
		r.add(Warn, "Reverse proxy", "Chưa đặt TRUSTED_PROXIES: mọi khách trông như cùng một IP và sẽ chặn lẫn nhau.")
	}
	if c.Cfg.Signup.TermsURL != "" {
		r.add(Warn, "Tự đăng ký", "Đang mở: người lạ tự tạo được cửa hàng. Chỉ nên mở khi đã có ý kiến pháp lý và kết quả kiểm thử xâm nhập. Điều khoản: %s", c.Cfg.Signup.TermsURL)
	}
	if c.Cfg.Mail == nil {
		r.add(Warn, "Email", "Chưa đặt SMTP_URL: có người đổi key cổng hay tạo API key thì không ai được báo, sự cố cũng không báo được, và mật khẩu của tài khoản mới hiện cho người vận hành thấy.")
	} else {
		r.add(OK, "Email", "Gửi qua %s", c.Cfg.Mail.Host)
	}
}

func (c Checker) database(ctx context.Context, r *report) bool {
	s := server{Host: c.DB.Config().ConnConfig.Host}
	before := time.Now()
	err := c.DB.QueryRow(ctx, `SELECT current_setting('server_version_num')::int, clock_timestamp(), (SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user),
		coalesce((SELECT ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()), false), (SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend'), current_setting('max_connections')::int`).
		Scan(&s.Version, &s.Now, &s.Bypass, &s.TLS, &s.Used, &s.Most)
	if err != nil {
		r.add(Bad, "Database", "Không kết nối được: %v", err)
		return false
	}
	s.report(r, before, c.Cfg.Production)
	pending, unknown, err := store.Status(ctx, c.DB)
	switch {
	case err != nil:
		r.add(Bad, "Cấu trúc database", "%v", err)
		return false
	case len(unknown) > 0:
		r.add(Bad, "Cấu trúc database", "Đã được bản mới hơn nâng cấp. Hãy chạy đúng bản đó, hoặc khôi phục bản sao lưu lấy trước khi nâng cấp.")
		return false
	case len(pending) > 0:
		r.add(Warn, "Cấu trúc database", "Còn %d bước nâng cấp, sẽ tự chạy khi khởi động.", len(pending))
		return false
	}
	return true
}

// server là những gì database cho biết về chính nó.
type server struct {
	Version     int
	Now         time.Time
	Bypass, TLS bool
	Used, Most  int
	Host        string
}

func (s server) report(r *report, before time.Time, production bool) {
	if s.Version < 160000 {
		r.add(Warn, "Database", "PostgreSQL %d; phần mềm được kiểm thử với bản 16 trở lên.", s.Version/10000)
	} else {
		r.add(OK, "Database", "PostgreSQL %d, đang dùng %d trên %d kết nối", s.Version/10000, s.Used, s.Most)
	}
	if d := s.Now.Sub(before).Abs(); d > 30*time.Second {
		r.add(Bad, "Đồng hồ", "Máy này và database lệch nhau %s. Bật đồng bộ giờ (NTP) trên cả hai.", d.Round(time.Second))
	}
	if s.Bypass {
		level := Warn
		if production {
			level = Bad
		}
		r.add(level, "Quyền database", "Dịch vụ đang dùng tài khoản superuser hoặc BYPASSRLS, nên lớp ngăn cách merchant trong database không có tác dụng. Tạo tài khoản riêng chỉ sở hữu database này.")
	}
	if !s.TLS && !private(s.Host) {
		r.add(Bad, "Mã hoá database", "Kết nối tới %s không mã hoá. Thêm sslmode=verify-full vào DATABASE_URL.", s.Host)
	}
}

// private: tên máy trong mạng Docker (không có dấu chấm), socket, hoặc IP nội bộ.
func private(host string) bool {
	if strings.HasPrefix(host, "/") || !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

func (c Checker) verify(ctx context.Context) (int, error) {
	if !c.Cfg.Box.CanOpen() {
		return 0, secret.ErrSealed
	}
	return c.Svc.VerifySecrets(ctx, c.Cfg.UserKeys)
}

func (c Checker) data(ctx context.Context, r *report) {
	switch stale, err := c.verify(ctx); {
	case errors.Is(err, secret.ErrSealed):
		r.add(OK, "Khoá chính", "Tiến trình này không được giao quyền mở key của merchant, đúng như thiết kế. Muốn thử mở mọi key, chạy lệnh check với cấu hình của tiến trình worker.")
	case err != nil:
		r.add(Bad, "Khoá chính", "Không mở được dữ liệu đã lưu: %v. Đặt lại đúng khoá cũ; đừng nhập lại key cổng khi chưa chắc khoá đã mất.", err)
	case stale > 0:
		r.add(Warn, "Khoá chính", "Còn %d mục mã hoá bằng khoá cũ. Chạy lệnh rotate-keys rồi mới bỏ khoá cũ.", stale)
	default:
		r.add(OK, "Khoá chính", "Mở được mọi key đã lưu")
	}
	var admins, late int
	if err := c.DB.QueryRow(ctx, `SELECT (SELECT count(*) FROM admin_users WHERE is_platform_admin AND enabled),
		(SELECT count(*) FROM outbox o JOIN merchants m ON m.id = o.merchant_id AND m.enabled AND (o.connection_id IS NOT NULL OR m.webhook_url <> '') WHERE o.delivered_at IS NULL AND o.attempts < $1 AND o.next_attempt_at < now() - interval '10 minutes')`, notify.MaxAttempts).Scan(&admins, &late); err != nil {
		r.add(Bad, "Dữ liệu", "%v", err)
		return
	}
	switch admins {
	case 0:
		r.add(Warn, "Quản trị", "Chưa có tài khoản nào. Lấy link thiết lập bằng lệnh setup-link.")
	case 1:
		r.add(Warn, "Quản trị", "Chỉ có một quản trị nền tảng. Thêm một người nữa để không bị khoá ngoài khi mất điện thoại.")
	default:
		r.add(OK, "Quản trị", "%d quản trị nền tảng", admins)
	}
	if late > 0 {
		r.add(Bad, "Tác vụ nền", "%d webhook quá hạn hơn 10 phút chưa ai gửi. Tiến trình có ROLE=all hoặc worker đang không chạy.", late)
	}
	if seen, err := workerSeen(ctx, c.DB); err != nil {
		r.add(Bad, "Tiến trình nền", "%v", err)
	} else if seen == nil {
		r.add(Warn, "Tiến trình nền", "Chưa chạy lần nào. Cần một tiến trình có ROLE=all hoặc worker.")
	} else if time.Since(*seen) > workerGone {
		r.add(Bad, "Tiến trình nền", "Đã dừng từ %s. Webhook không được gửi và lịch trừ thẻ không chạy.", vn(*seen))
	} else {
		r.add(OK, "Tiến trình nền", "Đang chạy")
	}
	st, err := Load(ctx, c.DB)
	if err != nil {
		r.add(Bad, "Sao lưu", "%v", err)
		return
	}
	switch {
	case st.Backup == nil:
		r.add(Warn, "Sao lưu", "Chưa ghi nhận bản sao lưu nào.")
	case st.StaleBackup():
		r.add(Bad, "Sao lưu", "Bản gần nhất đã %d ngày. Xem lại lịch chạy sao lưu.", int(time.Since(*st.Backup).Hours()/24))
	default:
		r.add(OK, "Sao lưu", "Bản gần nhất lúc %s", vn(*st.Backup))
	}
	if st.Backup != nil && (st.Verified == nil || time.Since(*st.Verified) > 90*24*time.Hour) {
		r.add(Warn, "Thử khôi phục", "Chưa thử khôi phục trong 90 ngày qua. Bản sao lưu chưa thử thì chưa chắc dùng được.")
	}
	if st.RestoredFrom != nil {
		r.add(Warn, "Sau khôi phục", "Dữ liệu được khôi phục từ bản lúc %s, còn việc cần kiểm tra. Xem trang Hệ thống.", vn(*st.RestoredFrom))
	}
}

func vn(t time.Time) string {
	return t.In(time.FixedZone("ICT", 7*3600)).Format("02/01/2006 15:04")
}

// apiHosts là nơi phải gọi ra được để cổng hoạt động.
func apiHosts(production bool) map[string]string {
	if production {
		return map[string]string{"payos": "https://api-merchant.payos.vn", "stripe": "https://api.stripe.com", "momo": "https://payment.momo.vn", "zalopay": "https://openapi.zalopay.vn", "sepay": "https://pgapi.sepay.vn", "paypal": "https://api-m.paypal.com"}
	}
	return map[string]string{"payos": "https://api-merchant.payos.vn", "stripe": "https://api.stripe.com", "momo": "https://test-payment.momo.vn", "zalopay": "https://sb-openapi.zalopay.vn", "sepay": "https://pgapi-sandbox.sepay.vn", "paypal": "https://api-m.sandbox.paypal.com"}
}

func (c Checker) network(ctx context.Context, r *report) {
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	get := func(u string) (*http.Response, string, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return nil, "", err
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(res.Body, 100))
		return res, string(b), nil
	}
	self := func(r *report) {
		res, body, err := get(c.Cfg.PublicURL + "/readyz")
		switch {
		case err != nil:
			r.add(Warn, "Địa chỉ công khai", "Từ máy này không mở được %s: %v. Nếu mở được từ ngoài internet thì bỏ qua mục này.", c.Cfg.PublicURL, err)
		case res.StatusCode != 200 || body != "ok":
			r.add(Bad, "Địa chỉ công khai", "%s trả mã %d, không phải dịch vụ này. Kiểm tra DNS và reverse proxy.", c.Cfg.PublicURL, res.StatusCode)
		default:
			r.add(OK, "Địa chỉ công khai", "%s", c.Cfg.PublicURL)
			if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
				if left := time.Until(res.TLS.PeerCertificates[0].NotAfter); left < 14*24*time.Hour {
					r.add(Warn, "Chứng chỉ HTTPS", "Còn %d ngày là hết hạn. Hết hạn thì cổng ngừng gửi được kết quả.", int(left.Hours()/24))
				}
			}
		}
	}
	tasks := []func(*report){self}
	rows, _ := c.DB.Query(ctx, `SELECT DISTINCT provider, coalesce(settings->>'api_url','') FROM channels c JOIN merchants m ON m.id = c.merchant_id AND m.enabled WHERE c.enabled ORDER BY 1, 2`)
	used, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Provider, URL string }])
	if err != nil {
		r.add(Bad, "Cổng thanh toán", "%v", err)
	}
	for _, p := range used {
		target := apiHosts(c.Cfg.Production)[p.Provider]
		if p.URL != "" { // VNPAY: địa chỉ do merchant nhập
			if u, err := url.Parse(p.URL); err == nil {
				target = "https://" + u.Host
			}
		}
		if target == "" {
			continue
		}
		tasks = append(tasks, func(r *report) {
			name := "Gọi ra " + strings.TrimPrefix(target, "https://")
			res, _, err := get(target + "/") // mã trả về không quan trọng, chỉ cần tới được
			if err != nil {
				r.add(Bad, name, "Không tới được: %v. Mở tường lửa chiều ra cổng 443.", err)
				return
			}
			if at, err := http.ParseTime(res.Header.Get("Date")); err == nil {
				if d := time.Since(at).Abs(); d > 2*time.Minute {
					r.add(Bad, "Đồng hồ", "Lệch %s so với %s. Chữ ký có thời hạn sẽ bị từ chối; bật đồng bộ giờ (NTP).", d.Round(time.Second), target)
					return
				}
			}
			r.add(OK, name, "Tới được")
		})
	}
	out := make([]report, len(tasks))
	var wg sync.WaitGroup
	for i, f := range tasks {
		wg.Go(func() { f(&out[i]) })
	}
	wg.Wait()
	for _, o := range out {
		r.rs = append(r.rs, o.rs...)
	}
}
