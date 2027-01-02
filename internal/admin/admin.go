// Package admin là giao diện quản trị render phía máy chủ. Chỉ passkey cần JavaScript, và chỉ trang có passkey mới được chạy.
package admin

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

//go:embed templates/*.html templates/style.css templates/passkey.js
var files embed.FS

const cookieName = "pgw_session"

type ui struct {
	db     *pgxpool.Pool
	svc    *payment.Service
	acc    *account.Service
	rec    *recon.Service
	hooks  *notify.Service
	sys    System
	secure bool
	log    *slog.Logger
	pages  map[string]*template.Template
}

// page là dữ liệu chung của mọi trang.
type page struct {
	User     account.User
	Merchant *account.Merchant
	Nav, Msg string
	Err      string
	Data     any
	status   int    // khác 0: mã trả về của trang có lỗi, khi lỗi không phải do người dùng
	token    string // của phiên đang mở trang
}

func (p page) Can(role string) bool {
	return p.Merchant != nil && p.Merchant.Role.Allows(account.Role(role))
}

// messages: chỉ hiện thông báo theo mã cố định, không in chữ tuỳ ý từ URL.
var messages = map[string]string{
	"saved": "Đã lưu.", "erased": "Đã ẩn danh dữ liệu của khách. Thẻ đã lưu được gỡ ở phía cổng trong vài phút.", "synced": "Đã hỏi lại cổng.", "asked": "Đã xếp hàng hỏi lại cổng. Tải lại trang sau khoảng một phút.", "approved": "Đã duyệt giao dịch.", "rejected": "Đã từ chối giao dịch.", "refunded": "Đã hoàn vào số dư.", "refund_sent": "Đã ghi nhận lần hoàn. Kết quả ở mục Hoàn tiền bên dưới.",
	"revoked": "Đã thu hồi API key.", "disconnected": "Đã ngắt kết nối. Key của website hết hiệu lực ngay.", "removed": "Đã gỡ thành viên.", "linked": "Đã gửi link đặt mật khẩu cho chính chủ qua email.", "queued": "Đã xếp hàng gửi. Tải lại trang sau vài giây để xem kết quả.", "resolved": "Đã ghi nhận xử lý.", "noticed": "Đã đổi thông báo. Trang trạng thái cập nhật trong vòng một phút.", "confirmed": "Đã xác nhận. Hãy thực hiện lại thao tác vừa rồi.", "password": "Đã đổi mật khẩu. Hãy đăng nhập lại.",
	"passkey_added": "Đã thêm passkey. Từ giờ đăng nhập bằng passkey, mã 6 số không còn dùng được.", "passkey_removed": "Đã gỡ passkey.",
	"plan_bought": "Đã ghi lần mua gói. Bấm Trả để mở trang thanh toán; trả xong gói có hiệu lực ngay.",
	"closing":     "Cửa hàng đã ngừng nhận tiền và sẽ bị xoá dữ liệu sau 7 ngày.", "close_cancelled": "Cửa hàng không đóng nữa, nhận tiền lại bình thường.",
	"shop_opened": "Đã mở cửa hàng. Việc đầu tiên: thêm kênh thanh toán.", "shop_approved": "Đã duyệt. Hạn mức của cửa hàng giờ theo gói.", "review_asked": "Đã gửi. Người vận hành sẽ xem và báo lại.",
}

// Handler phục vụ mọi đường dẫn dưới /admin/. secure bật cờ Secure cho cookie.
func Handler(db *pgxpool.Pool, svc *payment.Service, acc *account.Service, rec *recon.Service, hooks *notify.Service, sys System, secure bool, log *slog.Logger) http.Handler {
	u := &ui{db: db, svc: svc, acc: acc, rec: rec, hooks: hooks, sys: sys, secure: secure, log: log, pages: map[string]*template.Template{}}
	layout := template.Must(template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html"))
	names, _ := files.ReadDir("templates")
	for _, f := range names {
		if n := f.Name(); strings.HasSuffix(n, ".html") && n != "layout.html" {
			u.pages[n] = template.Must(template.Must(layout.Clone()).ParseFS(files, "templates/"+n))
		}
	}

	mux := http.NewServeMux()
	for _, name := range []string{"style.css", "passkey.js"} {
		mux.HandleFunc("GET /admin/"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "max-age=300")
			http.ServeFileFS(w, r, files, "templates/"+name)
		})
	}
	mux.HandleFunc("GET /admin/login", func(w http.ResponseWriter, r *http.Request) {
		u.render(w, r, http.StatusOK, "login.html", page{Msg: messages[r.URL.Query().Get("msg")], Data: u.loginData("", localPath(r.URL.Query().Get("next")))})
	})
	mux.HandleFunc("POST /admin/login", u.login)
	mux.HandleFunc("GET /admin/setup", u.setup)
	mux.HandleFunc("POST /admin/setup", u.setup)
	mux.HandleFunc("GET /admin/set-password", u.setPassword)
	mux.HandleFunc("POST /admin/set-password", u.setPassword)
	mux.HandleFunc("GET /admin/forgot", u.forgot)
	mux.HandleFunc("POST /admin/forgot", u.forgot)
	if sys.Signup.TermsURL != "" {
		mux.HandleFunc("GET /admin/signup", u.signup)
		mux.HandleFunc("POST /admin/signup", u.signup)
		mux.HandleFunc("GET /admin/signup/confirm", u.confirmSignup)
		mux.HandleFunc("POST /admin/signup/confirm", u.confirmSignup)
		mux.HandleFunc("POST /admin/shops", u.user(u.sensitive(u.addShop)))
	}
	mux.HandleFunc("GET /admin/{$}", u.user(u.home))
	mux.HandleFunc("POST /admin/logout", u.logout)
	mux.HandleFunc("GET /admin/2fa", u.twoFactor)
	mux.HandleFunc("POST /admin/2fa", u.twoFactor)
	mux.HandleFunc("GET /admin/password", u.user(u.password))
	mux.HandleFunc("POST /admin/password", u.user(u.password))
	mux.HandleFunc("POST /admin/passkeys", u.user(u.sensitive(u.addPasskey)))
	mux.HandleFunc("POST /admin/passkeys/{id}/remove", u.user(u.sensitive(u.removePasskey)))

	mux.HandleFunc("GET /admin/connect", u.user(u.sensitive(u.connect)))
	mux.HandleFunc("POST /admin/connect", u.user(u.sensitive(u.connect)))

	mux.HandleFunc("POST /admin/merchants", u.platform(u.sensitive(u.createMerchant)))
	mux.HandleFunc("POST /admin/m/{m}/enabled", u.platform(u.merchantEnabled))
	mux.HandleFunc("GET /admin/shops/{m}", u.platform(u.shop))
	mux.HandleFunc("POST /admin/shops/{m}/plan", u.platform(u.sensitive(u.setPlan)))
	mux.HandleFunc("GET /admin/plans", u.platform(u.plans))
	mux.HandleFunc("POST /admin/plans", u.platform(u.sensitive(u.savePlan)))
	mux.HandleFunc("POST /admin/shops/{m}/approve", u.platform(u.sensitive(u.approveShop)))
	mux.HandleFunc("GET /admin/users", u.platform(u.users))
	mux.HandleFunc("POST /admin/users", u.platform(u.sensitive(u.users)))
	mux.HandleFunc("POST /admin/users/{id}/{action}", u.platform(u.sensitive(u.userAction)))
	mux.HandleFunc("GET /admin/system", u.platform(u.system))
	mux.HandleFunc("POST /admin/system/notice", u.platform(u.setNotice))
	mux.HandleFunc("POST /admin/system/restored", u.platform(u.sensitive(u.ackRestore)))
	mux.HandleFunc("GET /admin/audit", u.platform(u.platformAudit))

	for _, a := range u.merchantRoutes() {
		mux.HandleFunc(a.pattern, u.merchant(a.need, a.fn))
	}

	csrf := http.NewCrossOriginProtection() // chặn POST từ trang khác nguồn
	return csrf.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		limit := int64(64 << 10)
		if _, pattern := mux.Handler(r); pattern == "POST "+uploadPattern {
			limit = maxUpload
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		mux.ServeHTTP(w, r)
	}))
}

const policy = "default-src 'none'; style-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// scripts cho trang đang trả lời chạy JavaScript của chính trang quản trị. Chữ do người dùng nhập vẫn không chạy được.
func scripts(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", policy+"; script-src 'self'")
}

type merchantRoute struct {
	pattern string
	need    account.Role
	fn      pageFunc
}

// merchantRoutes là mọi trang của một merchant. Kiểm thử quét hết danh sách này bằng người của merchant khác.
func (u *ui) merchantRoutes() []merchantRoute {
	return []merchantRoute{
		{"GET /admin/m/{m}", account.Viewer, u.transactions},
		{"GET /admin/m/{m}/transactions.csv", account.Viewer, u.exportCSV},
		{"GET /admin/m/{m}/t/{ref}", account.Viewer, u.transaction},
		{"POST /admin/m/{m}/t/{ref}/sync", account.Operator, u.sync},
		{"POST /admin/m/{m}/t/{ref}/review", account.Admin, u.sensitive(u.review)},
		{"GET /admin/m/{m}/t/{ref}/refund", account.Admin, u.sensitive(u.gatewayRefundForm)},
		{"POST /admin/m/{m}/t/{ref}/refund", account.Admin, u.sensitive(u.gatewayRefund)},
		{"POST /admin/m/{m}/refunds/{ref}/close", account.Admin, u.sensitive(u.closeRefund)},
		{"POST /admin/m/{m}/t/{ref}/refund/outside", account.Admin, u.sensitive(u.outsideRefund)},
		{"GET /admin/m/{m}/payments", account.Viewer, u.payments},
		{"GET /admin/m/{m}/payments/{id}", account.Viewer, u.payment},
		{"POST /admin/m/{m}/payments/{id}/{action}", account.Operator, u.closePayment},
		{"GET /admin/m/{m}/reports", account.Viewer, u.report},
		{"GET /admin/m/{m}/reports.csv", account.Viewer, u.reportCSV},
		{"GET /admin/m/{m}/links", account.Viewer, u.links},
		{"POST /admin/m/{m}/links", account.Operator, u.links},
		{"GET /admin/m/{m}/links/{id}", account.Viewer, u.linkPage},
		{"POST /admin/m/{m}/links/{id}", account.Operator, u.setLink},
		{"GET /admin/m/{m}/leave", account.Admin, u.leave},
		{"POST /admin/m/{m}/leave/export", account.Admin, u.sensitive(u.exportAll)},
		{"POST /admin/m/{m}/leave/close", account.Admin, u.sensitive(u.closeShop)},
		{"POST /admin/m/{m}/leave/cancel", account.Admin, u.sensitive(u.cancelClose)},
		{"GET /admin/m/{m}/plan", account.Viewer, u.plan},
		{"POST /admin/m/{m}/plan/review", account.Admin, u.askReview},
		{"POST /admin/m/{m}/plan/buy", account.Admin, u.buyPlan},
		{"GET /admin/m/{m}/integration", account.Admin, u.sensitive(u.integration)},
		{"POST /admin/m/{m}/integration/{part}", account.Admin, u.sensitive(u.setIntegration)},
		{"POST /admin/m/{m}/connections/{id}/remove", account.Admin, u.sensitive(u.disconnect)},
		{"GET /admin/m/{m}/recon", account.Viewer, u.reconList},
		{"POST /admin/m/{m}/recon/api", account.Operator, u.reconAPI},
		{"POST " + uploadPattern, account.Operator, u.reconUpload},
		{"GET /admin/m/{m}/recon/{id}", account.Viewer, u.reconRun},
		{"POST /admin/m/{m}/recon/{id}/start", account.Operator, u.reconStart},
		{"POST /admin/m/{m}/recon/{id}/items/{item}", account.Operator, u.reconResolve},
		{"GET /admin/m/{m}/autopay", account.Viewer, u.autopay},
		{"POST /admin/m/{m}/autopay", account.Admin, u.sensitive(u.createAutopay)},
		{"POST /admin/m/{m}/autopay/{id}/{action}", account.Admin, u.setAutopay},
		{"POST /admin/m/{m}/autopay/cards/{id}/remove", account.Admin, u.removeCard},
		{"GET /admin/m/{m}/webhook", account.Operator, u.webhook},
		{"POST /admin/m/{m}/webhook/url", account.Admin, u.sensitive(u.webhookURL)},
		{"POST /admin/m/{m}/webhook/secret", account.Admin, u.sensitive(u.webhookSecret)},
		{"POST /admin/m/{m}/webhook/drop-secret", account.Admin, u.sensitive(u.webhookDropSecret)},
		{"POST /admin/m/{m}/webhook/ping", account.Operator, u.webhookPing},
		{"POST /admin/m/{m}/webhook/{id}/retry", account.Operator, u.webhookRetry},
		{"GET /admin/m/{m}/channels", account.Admin, u.channels},
		{"GET /admin/m/{m}/channels/new", account.Admin, u.sensitive(u.newChannel)},
		{"POST /admin/m/{m}/channels/new", account.Admin, u.sensitive(u.newChannel)},
		{"GET /admin/m/{m}/channels/{code}/edit", account.Admin, u.sensitive(u.editChannel)},
		{"POST /admin/m/{m}/channels/{code}/edit", account.Admin, u.sensitive(u.editChannel)},
		{"GET /admin/m/{m}/keys", account.Admin, u.sensitive(u.keys)},
		{"POST /admin/m/{m}/keys", account.Admin, u.sensitive(u.keys)},
		{"POST /admin/m/{m}/keys/{id}/revoke", account.Admin, u.sensitive(u.revokeKey)},
		{"GET /admin/m/{m}/members", account.Admin, u.members},
		{"POST /admin/m/{m}/members", account.Admin, u.sensitive(u.members)},
		{"POST /admin/m/{m}/members/{id}/remove", account.Admin, u.sensitive(u.removeMember)},
		{"POST /admin/m/{m}/support/{action}", account.Admin, u.sensitive(u.support)},
		{"GET /admin/m/{m}/audit", account.Admin, u.audit},
		{"GET /admin/m/{m}/audit/keys", account.Admin, u.keyOpens},
		{"GET /admin/m/{m}/privacy", account.Admin, u.sensitive(u.privacy)},
		{"POST /admin/m/{m}/privacy/retention", account.Admin, u.sensitive(u.setRetention)},
		{"POST /admin/m/{m}/privacy/export", account.Admin, u.sensitive(u.exportCustomer)},
		{"POST /admin/m/{m}/privacy/erase", account.Admin, u.sensitive(u.eraseCustomer)},
	}
}

type pageFunc func(w http.ResponseWriter, r *http.Request, p page)

func (u *ui) user(next pageFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(cookieName); err == nil {
			usr, ok, err := u.acc.Session(r.Context(), c.Value)
			if err != nil {
				u.fail(w, r, page{}, err)
				return
			}
			if ok && usr.ConfirmedAt == nil { // mới đúng mật khẩu
				http.Redirect(w, r, "/admin/2fa"+nextQuery(r), http.StatusSeeOther)
				return
			}
			if ok {
				next(w, r, page{User: usr, Msg: messages[r.URL.Query().Get("msg")], token: c.Value})
				return
			}
		}
		http.Redirect(w, r, "/admin/login"+nextQuery(r), http.StatusSeeOther)
	}
}

// nextQuery nhớ trang đang mở để đăng nhập xong quay lại đúng đó.
func nextQuery(r *http.Request) string {
	if r.Method != http.MethodGet || r.URL.Path == "/admin/" {
		return ""
	}
	return "?next=" + url.QueryEscape(r.URL.RequestURI())
}

type loginData struct {
	Email, Next    string
	Forgot, Signup bool // có cho tự đặt lại mật khẩu, tự mở cửa hàng
}

func (u *ui) loginData(email, next string) loginData {
	return loginData{Email: email, Next: next, Forgot: u.acc.Links(), Signup: u.sys.Signup.TermsURL != ""}
}

func (u *ui) platform(next pageFunc) http.HandlerFunc {
	return u.user(func(w http.ResponseWriter, r *http.Request, p page) {
		if !p.User.IsPlatformAdmin {
			u.notFound(w, r, p)
			return
		}
		next(w, r.WithContext(store.System(r.Context())), p)
	})
}

// merchant nạp merchant trên URL và kiểm tra vai trò; không có quyền xem thì như không tồn tại.
func (u *ui) merchant(need account.Role, next pageFunc) http.HandlerFunc {
	return u.user(func(w http.ResponseWriter, r *http.Request, p page) {
		m, ok, err := u.acc.Access(r.Context(), p.User, r.PathValue("m"))
		if err != nil {
			u.fail(w, r, p, err)
			return
		}
		if !ok {
			u.notFound(w, r, p)
			return
		}
		p.Merchant = &m
		if m.SupportEnds != nil {
			if err := u.acc.LogSupport(store.Merchant(r.Context(), m.ID), p.User.Actor(), m.ID, r.Method, r.URL.Path); err != nil {
				u.fail(w, r, p, err)
				return
			}
		}
		if !m.Role.Allows(need) {
			p.Err = "Bạn không có quyền thực hiện thao tác này."
			u.render(w, r, http.StatusForbidden, "error.html", p)
			return
		}
		next(w, r.WithContext(store.Merchant(r.Context(), m.ID)), p)
	})
}

func (u *ui) render(w http.ResponseWriter, _ *http.Request, status int, name string, p page) {
	var buf bytes.Buffer
	if err := u.pages[name].ExecuteTemplate(&buf, "layout.html", p); err != nil {
		u.log.Error("render lỗi", "page", name, "err", err)
		http.Error(w, "lỗi hệ thống", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

func (u *ui) notFound(w http.ResponseWriter, r *http.Request, p page) {
	p.Err = "Không tìm thấy trang này."
	u.render(w, r, http.StatusNotFound, "error.html", p)
}

// userError trả câu có thể hiện cho người dùng, ok=false nếu là lỗi hệ thống.
func userError(err error) (string, bool) {
	var ae account.Error
	var pe *payment.Error
	var re recon.Error
	var ne notify.Error
	switch {
	case errors.As(err, &ne):
		return string(ne), true
	case errors.As(err, &re):
		return string(re), true
	case errors.As(err, &ae):
		return string(ae), true
	case errors.As(err, &pe):
		return pe.Message, true
	}
	return "", false
}

// fail hiện trang lỗi riêng.
func (u *ui) fail(w http.ResponseWriter, r *http.Request, p page, err error) {
	if payment.IsCode(err, payment.CodeNotFound) {
		u.notFound(w, r, p)
		return
	}
	status := http.StatusBadRequest
	msg, ok := userError(err)
	if !ok {
		u.log.Error("trang quản trị lỗi", "path", r.URL.Path, "err", err)
		msg, status = "Lỗi hệ thống, hãy thử lại.", http.StatusInternalServerError
	}
	p.Err = msg
	u.render(w, r, status, "error.html", p)
}

func done(w http.ResponseWriter, r *http.Request, path, msg string) {
	http.Redirect(w, r, path+"?msg="+msg, http.StatusSeeOther)
}

func (p page) base() string { return "/admin/m/" + p.Merchant.Code }

func (u *ui) login(w http.ResponseWriter, r *http.Request) {
	ip := remoteIP(r)
	email, next := r.PostFormValue("email"), localPath(r.PostFormValue("next"))
	token, err := u.acc.Login(r.Context(), email, r.PostFormValue("password"), ip)
	if err != nil {
		msg, ok := userError(err)
		if !ok {
			u.fail(w, r, page{}, err)
			return
		}
		status := http.StatusUnauthorized
		if err == account.ErrTooMany {
			status = http.StatusTooManyRequests
		}
		u.render(w, r, status, "login.html", page{Err: msg, Data: u.loginData(email, next)})
		return
	}
	u.cookie(w, token, int(account.SessionTTL.Seconds()))
	http.Redirect(w, r, "/admin/2fa?next="+url.QueryEscape(next), http.StatusSeeOther)
}

func (u *ui) cookie(w http.ResponseWriter, v string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: v, Path: "/admin", MaxAge: maxAge,
		HttpOnly: true, Secure: u.secure, SameSite: http.SameSiteLaxMode})
}

func (u *ui) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		if err := u.acc.Logout(r.Context(), c.Value); err != nil {
			u.fail(w, r, page{}, err)
			return
		}
	}
	u.cookie(w, "", -1)
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// ---- Định dạng ----

var vnTime = time.FixedZone("ICT", 7*3600)

func label(m map[string]string) func(any) string {
	return func(v any) string {
		s := toString(v)
		if l, ok := m[s]; ok {
			return l
		}
		return s
	}
}

func toString(v any) string {
	if r, ok := v.(account.Role); ok {
		return string(r)
	}
	s, _ := v.(string)
	return s
}

var statusNames = map[string]string{"pending": "Chờ thanh toán", "paid": "Thành công", "failed": "Thất bại",
	"expired": "Hết hạn", "review": "Cần kiểm tra", "not_found": "Không có"}

var scopeNames = map[string]string{payment.ScopeCheckout: "Tạo thanh toán", payment.ScopeRead: "Xem thanh toán", payment.ScopeCharge: "Trừ thẻ đã lưu", payment.ScopeRefund: "Hoàn tiền cho khách", "wallet": "Số dư (đã bỏ)"}

var funcs = template.FuncMap{
	"money":        payment.FormatMoney,
	"amounts":      amounts,
	"planform":     newPlanForm,
	"amount":       func(n int64, cur string) string { return strings.TrimSuffix(payment.FormatMoney(n, cur), " "+cur) },
	"deref":        func(p *int64) int64 { return *p },
	"deref_s":      func(p *string) string { return *p },
	"time":         func(t time.Time) string { return t.In(vnTime).Format("02/01/2006 15:04:05") },
	"status":       label(statusNames),
	"role":         label(map[string]string{"viewer": "Người xem", "operator": "Vận hành", "admin": "Quản trị"}),
	"reason":       label(map[string]string{payment.CodeNotFound: "Thẻ không còn dùng được", payment.CodeDisabled: "Kênh đang tắt", payment.CodeInvalid: "Yêu cầu không còn hợp lệ", "create_failed": "Cổng không tạo được thanh toán", "amount_mismatch": "Cổng báo khác số tiền yêu cầu", "rejected": "Người duyệt từ chối"}),
	"refundstatus": label(map[string]string{"pending": "Đang chờ cổng", "succeeded": "Đã hoàn", "failed": "Không hoàn được"}),
	"refundreason": label(map[string]string{"not_received": "Cổng không nhận được yêu cầu", "closed_by_admin": "Người quản trị kết luận là không hoàn"}),
	"clock":        func(t time.Time) string { return t.In(vnTime).Format("15:04:05") },
	"date":         func(t time.Time) string { return t.In(vnTime).Format("02/01/2006") },
	"runstatus":    label(map[string]string{"draft": "Chờ chọn cột", "queued": "Chờ tới lượt", "running": "Đang chạy", "done": "Hoàn tất", "failed": "Lỗi"}),
	"kind": label(map[string]string{recon.KindAmount: "Lệch số tiền", recon.KindStatus: "Lệch trạng thái", recon.KindMissingProvider: "Thiếu phía cổng",
		recon.KindMissingLocal: "Thiếu phía hệ thống", recon.KindDuplicate: "Trùng dòng", recon.KindBadRow: "Không đọc được dòng", recon.KindUnchecked: "Không kiểm tra được", recon.KindReversed: "Đã hoàn hoặc khiếu nại"}),
	"dispute": label(map[string]string{"inquiry": "Ngân hàng đang hỏi", "open": "Đang bị khiếu nại", "won": "Bạn thắng", "lost": "Bạn thua, tiền đã trả lại khách", "closed": "Đã khép lại"}),
	"origin":  label(map[string]string{"gateway": "làm ở phía cổng", "manual": "ghi lại"}),
	"every":   label(map[string]string{"day": "Hằng ngày", "week": "Hằng tuần", "month": "Hằng tháng"}),
	"pause": label(map[string]string{"wallet_removed": "hệ thống không còn giữ số dư; chỉ chạy tiếp khi ứng dụng của bạn tự cộng credit lúc nhận payment.paid", "manual": "do người dùng hoặc hệ thống của bạn", "restored": "dữ liệu vừa được khôi phục; kiểm tra ở cổng xem kỳ này đã trừ chưa rồi mới chạy tiếp", "authentication_required": "ngân hàng đòi khách xác thực, cần khách lưu lại thẻ",
		"expired_card": "thẻ hết hạn", "lost_card": "ngân hàng từ chối thẻ", "stolen_card": "ngân hàng từ chối thẻ", "pickup_card": "ngân hàng từ chối thẻ",
		"unlinked": "khách đã gỡ liên kết ví hoặc liên kết hết hạn, cần khách liên kết lại", "cannot_pay": "ví không đủ tiền, vượt hạn mức hoặc bị khoá", "insufficient_funds": "thẻ không đủ tiền", "create_failed": "cổng từ chối yêu cầu", "expired": "không có kết quả từ cổng",
		payment.CodeDisabled: "kênh đang tắt", payment.CodeInvalid: "yêu cầu không còn hợp lệ, xem thẻ và quy tắc credit", payment.CodeNotFound: "thẻ không còn dùng được", payment.CodeOutOfRange: "số tiền ngoài hạn mức của kênh"}),
	"scope":    label(scopeNames),
	"join":     strings.Join,
	"delivery": label(map[string]string{"delivered": "Đã nhận", "dead": "Không gửi được", "waiting": "Đang chờ gửi"}),
	"action": label(map[string]string{"merchant.create": "Tạo merchant", "merchant.enable": "Mở merchant", "merchant.disable": "Khoá merchant",
		"merchant.approve": "Duyệt merchant", "merchant.ask_review": "Xin duyệt merchant", "merchant.export": "Tải toàn bộ dữ liệu", "merchant.close": "Đóng cửa hàng", "merchant.close_cancel": "Thôi đóng cửa hàng", "merchant.close_waiting": "Chưa đóng được vì còn việc dở", "merchant.closed": "Đã đóng cửa hàng và xoá key cổng", "plan.buy": "Mua gói", "plan.paid": "Nhận phí gói", "plan.set": "Đặt gói bằng tay", "plan.save": "Sửa gói", "merchant.hold": "Tự khoá merchant vì bị báo lừa đảo", "user.forgot": "Xin link đặt lại mật khẩu",
		"channel.create": "Tạo kênh", "channel.update": "Sửa kênh", "api_key.create": "Tạo API key", "api_key.revoke": "Thu hồi API key", "connection.approve": "Đồng ý kết nối", "connection.create": "Kết nối website", "connection.remove": "Ngắt kết nối website",
		"member.set": "Đặt thành viên", "member.login_reset": "Đặt lại cách đăng nhập của thành viên", "support.grant": "Cho người vận hành vào hỗ trợ", "support.revoke": "Đóng quyền hỗ trợ", "support.access": "Người hỗ trợ mở trang", "member.remove": "Gỡ thành viên", "transaction.sync": "Đồng bộ giao dịch",
		"review.approve": "Duyệt giao dịch lệch tiền", "link.create": "Tạo link thanh toán", "link.enabled": "Bật hoặc tắt link thanh toán", "merchant.embed": "Đổi quyền nhúng trang thanh toán", "payment.credit_ack": "Ghi nhận đã cộng credit", "payment.refund": "Hoàn tiền qua cổng", "payment.refund_closed": "Kết luận lần hoàn tiền", "refund.outside": "Hoàn tiền ở nơi khác", "payment.disputed": "Khách khiếu nại", "payment.duplicate_resolved": "Ghi nhận đã hoàn khoản trả trùng",
		"credit_rule.set": "Đặt quy tắc credit", "credit_rule.remove": "Bỏ quy tắc credit", "return_origins.set": "Đổi tên miền quay về", "merchant.wallet": "Đổi chế độ giữ số dư", "review.reject": "Từ chối giao dịch", "keys.rotate": "Đổi khoá mã hoá", "keys.replace": "Đổi khoá riêng của merchant", "webhook.update": "Đổi URL webhook", "webhook.replace_secret": "Đổi khoá ký webhook", "webhook.drop_old_secret": "Ngừng khoá ký webhook cũ", "webhook.ping": "Gửi thử webhook", "webhook.retry": "Gửi lại webhook",
		"autopay.create": "Tạo lịch trừ thẻ", "autopay.pause": "Tạm dừng lịch trừ thẻ", "autopay.resume": "Chạy tiếp lịch trừ thẻ", "autopay.cancel": "Huỷ lịch trừ thẻ", "card.remove": "Gỡ thẻ đã lưu", "debit.refund": "Hoàn lại lần trừ",
		"privacy.retention": "Đổi thời hạn giữ dữ liệu khách", "customer.export": "Tải dữ liệu của một khách", "customer.erase": "Ẩn danh một khách", "recon.start": "Chạy đối soát", "recon.resolve": "Xử lý chênh lệch",
		"system.restore": "Khôi phục từ bản sao lưu", "status.notice": "Đổi thông báo trên trang trạng thái", "system.restore_ack": "Xác nhận đã kiểm tra sau khôi phục", "user.create": "Tạo tài khoản", "user.login": "Đăng nhập", "user.enable": "Mở tài khoản", "user.disable": "Khoá tài khoản",
		"user.totp_enable": "Bật xác thực hai bước", "user.totp_reset": "Gỡ xác thực hai bước", "user.passkey_add": "Thêm passkey", "user.passkey_remove": "Gỡ passkey", "user.recovery_code": "Dùng mã dự phòng", "user.reset_password": "Đặt lại mật khẩu", "user.change_password": "Đổi mật khẩu"}),
}
