package payment

import "time"

// View là dạng JSON công khai của giao dịch, dùng chung cho API và webhook gửi đi.
type View struct {
	Ref           string     `json:"ref"`
	RequestID     string     `json:"request_id"`
	AccountRef    string     `json:"account_ref"`
	Channel       string     `json:"channel"`
	Status        string     `json:"status"`
	Amount        int64      `json:"amount"`
	PaidAmount    *int64     `json:"paid_amount"`
	Currency      string     `json:"currency"`
	Description   string     `json:"description"`
	FailureReason string     `json:"failure_reason,omitempty"`
	ProviderTxnID string     `json:"provider_txn_id,omitempty"`
	PayURL        string     `json:"pay_url,omitempty"`
	QRData        string     `json:"qr_data,omitempty"`
	CardID        string     `json:"card_id,omitempty"`
	AutopayID     string     `json:"autopay_id,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	ExpiresAt     time.Time  `json:"expires_at"`
	PaidAt        *time.Time `json:"paid_at"`
}

func (t Transaction) View() View {
	return View{t.Ref, t.RequestID, t.AccountRef, t.ChannelCode, t.Status, t.Amount, t.PaidAmount, t.Currency,
		t.Description, t.FailureReason, t.ProviderTxnID, t.PayURL, t.QRData, t.CardUID, t.AutopayUID, t.CreatedAt, t.ExpiresAt, t.PaidAt}
}
