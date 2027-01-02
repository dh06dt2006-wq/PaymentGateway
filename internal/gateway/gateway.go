// Package gateway định nghĩa interface chung mà mọi cổng thanh toán phải hiện thực.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

var (
	ErrInvalidSignature = errors.New("sai chữ ký")
	// ErrIgnored: webhook hợp lệ nhưng không liên quan tới kết quả thanh toán.
	ErrIgnored = errors.New("sự kiện không cần xử lý")
)

// Client là đường gọi tới cổng. Không đi theo chuyển hướng: khoá trong header sẽ sang một địa chỉ không ai kiểm.
// rt nil là đường truyền thường.
func Client(timeout time.Duration, rt http.RoundTripper) *http.Client {
	return &http.Client{Timeout: timeout, Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Rejection là lỗi do chính cổng trả về. Nội dung được hiện cho người quản trị
// nên không được chứa bí mật.
type Rejection struct{ Code, Message string }

func (r *Rejection) Error() string {
	return fmt.Sprintf("cổng từ chối, mã %s: %s", r.Code, r.Message)
}

type Provider interface {
	Info() Info
	CreatePayment(ctx context.Context, cfg Config, req PaymentRequest) (Payment, error)
	// ParseWebhook phải kiểm tra chữ ký trước khi trả kết quả.
	ParseWebhook(cfg Config, req WebhookRequest) (Result, error)
	WebhookReply(o Outcome) Reply
	// Query chỉ trả StatusFailed khi cổng nói rõ thanh toán thất bại;
	// lỗi mạng, lỗi request hay mã lạ phải trả error hoặc StatusPending.
	Query(ctx context.Context, cfg Config, q QueryRequest) (Result, error)
}

type Info struct {
	Code, Name string
	Currencies []string
	Fields     []Field
}

// Field mô tả một trường cấu hình riêng của cổng.
type Field struct {
	Key, Label, Help, Default string
	Secret, Required          bool
	Check                     func(value string) error // không bắt buộc; lỗi trả về không được chứa value, vì trường có thể là bí mật
}

// Config là cấu hình đã giải mã của một kênh. Mọi cách in đều bị che.
type Config struct{ values map[string]string }

func NewConfig(v map[string]string) Config  { return Config{values: v} }
func (c Config) Get(key string) string      { return c.values[key] }
func (Config) Format(f fmt.State, _ rune)   { f.Write([]byte("[REDACTED]")) }
func (Config) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED]"`), nil }

type PaymentRequest struct {
	Ref, AccountRef, Description, ClientIP string
	Amount                                 int64
	Currency                               string
	ReturnURL, NotifyURL                   string
	CreatedAt, ExpiresAt                   time.Time
}

type Payment struct {
	PayURL, QRData, ProviderOrderID string
}

type QueryRequest struct {
	Ref, ProviderOrderID string
	Card                 Card // khác rỗng: giao dịch trừ thẻ đã lưu
	Amount               int64
	Currency             string
	CreatedAt            time.Time
	Refunded             int64 // đã hoàn qua hệ thống này; 0 mà cổng báo có hoàn là hoàn ở nơi khác
}

type WebhookRequest struct {
	Method string
	Query  url.Values
	Header http.Header
	Body   []byte
}

type Status string

const (
	StatusPaid     Status = "paid"
	StatusPending  Status = "pending"
	StatusFailed   Status = "failed"
	StatusNotFound Status = "not_found"
)

type Result struct {
	Ref, ProviderTxnID string
	Status             Status
	Amount             int64 // đơn vị nhỏ nhất
	Currency           string
	RawCode            string
	// SingleTransfer: Amount chỉ là một lần chuyển khoản, chưa chắc là tổng đã
	// nhận. Khi khác số tiền yêu cầu, tổng được hỏi lại bằng Query.
	SingleTransfer bool
	// Unsigned: chữ ký không bảo vệ nội dung webhook, hoặc không có chữ ký. Chỉ được dùng để biết phải hỏi lại đơn nào.
	Unsigned bool
	// Approved: khách đã đồng ý trả nhưng cổng chờ lệnh thu, xem Capturer.
	Approved bool
	// CardSession khác rỗng: webhook báo về phiên lưu thẻ của Ref, không phải một
	// khoản thanh toán. Kết quả được hỏi lại bằng CardVault.CardResult.
	CardSession string
	// Reversal: webhook báo khoản thu có mã ProviderTxnID vừa được hoàn hoặc bị khiếu nại. Chi tiết được hỏi
	// lại bằng ReversalReader.
	Reversal bool
}

// Capturer là phần cần có của cổng thu tiền bằng hai bước: khách đồng ý, rồi hệ thống ra lệnh thu.
type Capturer interface {
	// Capture gọi lặp lại không được thu thêm lần nào. Lỗi nghĩa là chưa rõ kết quả, phải hỏi lại bằng Query.
	Capture(ctx context.Context, cfg Config, q QueryRequest) (Result, error)
}

// CardVault là phần cổng có thể hỗ trợ thêm: lưu thẻ ở phía cổng rồi trừ tiền khi
// khách vắng mặt. Hệ thống này không bao giờ thấy số thẻ.
type CardVault interface {
	SetupCard(ctx context.Context, cfg Config, r CardSetup) (CardSession, error)
	CardResult(ctx context.Context, cfg Config, sessionID string) (CardResult, error)
	// ChargeCard trừ tiền ngay. Lỗi Rejection nghĩa là chắc chắn chưa trừ; lỗi khác
	// là chưa rõ kết quả, và phải tra lại bằng Query chứ không được gọi lần nữa.
	ChargeCard(ctx context.Context, cfg Config, r PaymentRequest, c Card) (providerOrderID string, res Result, err error)
	RemoveCard(ctx context.Context, cfg Config, c Card) error // thẻ không còn cũng là thành công
}

type CardSetup struct {
	Ref, ReturnURL, NotifyURL string
	CreatedAt                 time.Time
}

type CardSession struct{ ID, URL string }

// Card là mã tham chiếu do cổng cấp.
type Card struct{ Customer, Method string }

type CardResult struct {
	Ref               string
	Status            Status // paid: đã lưu; failed: phiên hết hạn
	Card              Card
	Brand, Last4      string
	ExpMonth, ExpYear int
}

// Refunder là phần cổng có thể hỗ trợ thêm: trả tiền lại cho khách qua chính cổng đã thu.
type Refunder interface {
	// Refund được gọi đúng một lần cho mỗi Ref. Lỗi Rejection nghĩa là chắc chắn chưa hoàn; lỗi khác là
	// chưa rõ kết quả, và phải tra bằng QueryRefund chứ không được gọi lần nữa.
	Refund(ctx context.Context, cfg Config, r RefundRequest) (RefundResult, error)
	// QueryRefund chỉ kết luận khi cổng nói rõ về đúng lần hoàn này; không chắc thì trả lỗi.
	QueryRefund(ctx context.Context, cfg Config, r RefundRequest) (RefundResult, error)
}

type RefundRequest struct {
	Ref                          string // mã của lần hoàn: yymmdd và 9 chữ số
	PaymentRef, ProviderTxnID    string // giao dịch gốc
	Amount, Paid, RefundedBefore int64  // Paid: số đã thu; RefundedBefore: các lần hoàn trước
	Currency                     string
	PaymentCreatedAt, CreatedAt  time.Time
	ProviderRefundID             string // có khi tra lại
}

// RefundResult: StatusPaid là tiền đã được trả cho khách, StatusPending là cổng đã nhận nhưng chưa xong.
type RefundResult struct {
	Status           Status
	ProviderRefundID string
	RawCode          string
}

// Outcome là kết quả xử lý, để mỗi cổng trả lời webhook theo chuẩn riêng.
type Outcome string

const (
	OutcomeOK               Outcome = "ok"
	OutcomeDuplicate        Outcome = "duplicate"
	OutcomeIgnored          Outcome = "ignored"
	OutcomeNotFound         Outcome = "not_found"
	OutcomeAmountMismatch   Outcome = "amount_mismatch"
	OutcomeInvalidSignature Outcome = "invalid_signature"
	OutcomeBadRequest       Outcome = "bad_request"
	OutcomeError            Outcome = "error" // lỗi tạm thời, cổng nên gửi lại
)

type Reply struct {
	Status      int
	ContentType string
	Body        string
}

// Registry giữ các cổng đã đăng ký theo mã.
type Registry map[string]Provider

func NewRegistry(ps ...Provider) Registry {
	r := Registry{}
	for _, p := range ps {
		code := p.Info().Code
		if _, dup := r[code]; dup {
			panic("cổng đăng ký trùng: " + code)
		}
		r[code] = p
	}
	return r
}

// SplitConfig kiểm tra cấu hình nhập vào theo khai báo của cổng, điền mặc định
// và tách phần công khai khỏi phần bí mật. saved là các bí mật đã lưu: để trống
// trường đó nghĩa là giữ nguyên, và nó sẽ không có trong secrets trả về.
func (i Info) SplitConfig(in, saved map[string]string) (settings, secrets map[string]string, err error) {
	settings, secrets = map[string]string{}, map[string]string{}
	for k := range in {
		if !slices.ContainsFunc(i.Fields, func(f Field) bool { return f.Key == k }) {
			return nil, nil, fmt.Errorf("cổng %s không có trường %q", i.Code, k)
		}
	}
	for _, f := range i.Fields {
		v := strings.TrimSpace(in[f.Key])
		if v == "" {
			v = f.Default
		}
		_, kept := saved[f.Key]
		switch {
		case v == "" && f.Secret && kept:
		case v == "" && f.Required:
			return nil, nil, fmt.Errorf("thiếu trường bắt buộc %q", f.Label)
		case v == "":
		default:
			if f.Check != nil {
				if err := f.Check(v); err != nil {
					return nil, nil, fmt.Errorf("%s: %w", f.Label, err)
				}
			}
			if f.Secret {
				secrets[f.Key] = v
			} else {
				settings[f.Key] = v
			}
		}
	}
	return settings, secrets, nil
}

// ErrReversed: khoản thu này đã được hoàn nhiều hơn số hệ thống biết, nhưng cổng không cho chi tiết.
// Người quản trị phải xem trên trang của cổng rồi tự ghi lại.
var ErrReversed = errors.New("cổng báo khoản này đã được hoàn ở nơi khác")

// ReversalReader là phần cổng có thể hỗ trợ thêm: liệt kê mọi lần tiền bị trả lại sau khi đã thu, kể cả những lần
// làm trên trang của cổng. Webhook chỉ báo có thay đổi; dữ liệu luôn lấy từ đây.
type ReversalReader interface {
	// Reversals có thể trả kết quả một phần kèm lỗi.
	Reversals(ctx context.Context, cfg Config, r ReversalRequest) (Reversals, error)
}

type ReversalRequest struct{ Ref, ProviderTxnID, Currency string }

type Reversals struct {
	Refunds  []SeenRefund
	Disputes []Dispute
}

// SeenRefund là một lần hoàn như cổng đang ghi. Ref khác rỗng khi lần đó do hệ thống này tạo.
type SeenRefund struct {
	ID, Ref string
	Amount  int64
	Status  Status // paid: tiền đã được trả cho khách
	RawCode string
	// Whole: cổng không gắn được mã của hệ thống này vào lần hoàn, nhưng mỗi khoản chỉ có một lần như vậy và luôn hoàn trọn.
	Whole bool
}

type DisputeStatus string

const (
	DisputeInquiry DisputeStatus = "inquiry" // ngân hàng mới hỏi, tiền chưa bị rút; vẫn hoàn được
	DisputeOpen    DisputeStatus = "open"    // tiền đã bị rút trong lúc chờ phân xử
	DisputeWon     DisputeStatus = "won"
	DisputeLost    DisputeStatus = "lost"
	DisputeClosed  DisputeStatus = "closed" // khép lại mà không thành khiếu nại
)

type Dispute struct {
	ID        string
	Status    DisputeStatus
	Amount    int64
	Currency  string
	Reason    string
	RespondBy time.Time // zero: không có hạn
}
