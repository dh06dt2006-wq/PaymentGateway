// Package payment chứa nghiệp vụ lõi: tạo thanh toán, xử lý webhook và quyết toán.
package payment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// Error là lỗi nghiệp vụ có thể trả nguyên văn cho người gọi API.
type Error struct{ Code, Message string }

func (e *Error) Error() string { return e.Message }

func errf(code, format string, a ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

const (
	CodeInvalid        = "invalid_request"
	CodeNotFound       = "not_found"
	CodeConflict       = "request_id_conflict"
	CodeOutOfRange     = "amount_out_of_range"
	CodeDisabled       = "channel_disabled"
	CodeProvider       = "provider_error"
	CodeUnauthorized   = "unauthorized"
	CodeScope          = "insufficient_scope"
	CodeIP             = "ip_not_allowed"
	CodeKeyLimit       = "key_limit_exceeded"
	CodePlan           = "plan_limit_exceeded"
	CodeClosing        = "merchant_closing"
	CodeRate           = "rate_limited"
	CodeRefundOverPaid = "refund_exceeds_payment"
	CodeNotRefundable  = "not_refundable"
)

const (
	// maxAmount nằm trong khoảng số nguyên JSON biểu diễn chính xác.
	maxAmount       = 1_000_000_000_000_000
	paymentTTL      = 15 * time.Minute
	providerTimeout = 35 * time.Second // MoMo yêu cầu chờ ít nhất 30 giây
)

// vnTime là giờ Việt Nam; cố định UTC+7 nên không cần tzdata.
var vnTime = time.FixedZone("ICT", 7*3600)

type Service struct {
	db        *pgxpool.Pool
	providers gateway.Registry
	box       *secret.Box
	publicURL string
	billing   string // mã merchant nhận phí dùng app
	log       *slog.Logger
	newRef    func(time.Time) string
}

func New(db *pgxpool.Pool, providers gateway.Registry, box *secret.Box, publicURL string, log *slog.Logger) *Service {
	return &Service{db: db, providers: providers, box: box, publicURL: publicURL, log: log, newRef: newRef}
}

// owned giới hạn ctx vào merchant sở hữu dòng có uid này. Dùng cho đường dẫn công khai, nơi chỉ biết mã của đơn.
func (s *Service) owned(ctx context.Context, table, column, uid string) (context.Context, error) {
	var id int64
	err := s.db.QueryRow(store.System(ctx), `SELECT merchant_id FROM `+table+` WHERE `+column+`=$1`, uid).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ctx, errf(CodeNotFound, "không tìm thấy")
	}
	return store.Merchant(ctx, id), err
}

// CanCallProviders: tiến trình được mở khoá của merchant để gọi cổng. Trang quản trị chạy riêng thì không,
// và phải nhờ tiến trình worker.
func (s *Service) CanCallProviders() bool { return s.box.CanOpen() }
