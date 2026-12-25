package recon

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const maxRows = 200_000

// Error là lỗi có thể hiện nguyên văn cho người dùng.
type Error string

func (e Error) Error() string { return string(e) }

// Table là nội dung file CSV đã tách cột.
type Table struct {
	Header []string
	Rows   [][]string
	Lines  []int // số dòng trong file của từng hàng
}

// Mapping chọn cột theo vị trí; -1 là không có.
type Mapping struct {
	Ref, ProviderRef, Amount, Status int
	Success                          []string // giá trị trạng thái nghĩa là đã thanh toán
}

var DefaultSuccess = []string{"00", "success", "successful", "succeeded", "paid", "completed",
	"thành công", "giao dịch thành công", "đã thanh toán"}

var aliases = [4][]string{
	{"ref", "mã đơn hàng", "mã đơn", "order id", "orderid", "order_id", "ordercode", "order code", "mã tham chiếu", "vnp_txnref",
		"app_trans_id", "apptransid", "client_reference_id", "mã giao dịch merchant", "mã giao dịch đối tác"},
	{"provider_ref", "provider_txn_id", "mã giao dịch", "transaction id", "transid", "trans id", "transaction_id", "zp_trans_id", "zptransid",
		"vnp_transactionno", "mã gd", "reference", "số tham chiếu", "payment_intent"},
	{"amount", "số tiền", "số tiền giao dịch", "giá trị giao dịch", "vnp_amount", "gross", "số tiền (vnd)"},
	{"status", "trạng thái", "tình trạng", "kết quả", "resultcode", "trạng thái giao dịch"},
}

func fold(s string) string { return strings.ToLower(norm.NFC.String(strings.TrimSpace(s))) }

func guess(header []string) (m [4]int, found int) {
	for i := range m {
		m[i] = -1
		for _, a := range aliases[i] { // theo thứ tự ưu tiên của tên
			if j := slices.IndexFunc(header, func(h string) bool { return fold(h) == a }); j >= 0 && !slices.Contains(m[:i], j) {
				m[i] = j
				found++
				break
			}
		}
	}
	return m, found
}

// ParseCSV tự nhận dấu phân cách và dòng tiêu đề (bỏ qua các dòng tựa đề phía trên).
func ParseCSV(data []byte) (Table, Mapping, error) {
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	if !utf8.Valid(data) || bytes.ContainsRune(data, 0) {
		return Table{}, Mapping{}, Error("File phải là CSV mã hoá UTF-8. Nếu mở từ Excel, hãy lưu lại dạng “CSV UTF-8”.")
	}
	var best Table
	var bestMap [4]int
	bestScore := -1
	var firstErr error
	for _, comma := range []rune{',', ';', '\t', '|'} {
		recs, lines, err := readAll(data, comma)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for i := range min(len(recs), 20) {
			m, found := guess(recs[i])
			score := found*1000 + len(recs[i])
			if len(recs[i]) >= 2 && score > bestScore {
				bestScore, bestMap = score, m
				best = Table{recs[i], recs[i+1:], lines[i+1:]}
			}
		}
	}
	var tooBig Error
	if errors.As(firstErr, &tooBig) {
		return Table{}, Mapping{}, tooBig
	}
	if bestScore < 0 || len(best.Rows) == 0 {
		if firstErr != nil {
			return Table{}, Mapping{}, Error("Không đọc được CSV: " + firstErr.Error())
		}
		return Table{}, Mapping{}, Error("File không có dữ liệu hoặc không có từ hai cột trở lên.")
	}
	return best, Mapping{bestMap[0], bestMap[1], bestMap[2], bestMap[3], DefaultSuccess}, nil
}

func readAll(data []byte, comma rune) (recs [][]string, lines []int, err error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma, r.FieldsPerRecord = comma, -1
	for {
		rec, err := r.Read()
		if err == io.EOF {
			return recs, lines, nil
		}
		if err != nil { // không bỏ qua lỗi: dấu nháy lệch có thể nuốt nhiều dòng
			return nil, nil, err
		}
		if !slices.ContainsFunc(rec, func(s string) bool { return strings.TrimSpace(s) != "" }) {
			continue
		}
		if len(recs) > maxRows {
			return nil, nil, Error(fmt.Sprintf("File quá %d dòng, hãy chia nhỏ theo ngày.", maxRows))
		}
		line, _ := r.FieldPos(0)
		recs, lines = append(recs, rec), append(lines, line)
	}
}

func (m Mapping) check(cols int) error {
	for _, c := range []int{m.Ref, m.ProviderRef, m.Amount, m.Status} {
		if c < -1 || c >= cols {
			return Error("Cột được chọn không có trong file.")
		}
	}
	if m.Ref < 0 && m.ProviderRef < 0 {
		return Error("Cần chọn cột mã giao dịch của hệ thống hoặc mã phía cổng.")
	}
	if m.Amount < 0 {
		return Error("Cần chọn cột số tiền.")
	}
	if m.Status >= 0 && len(m.Success) == 0 {
		return Error("Cần nhập ít nhất một giá trị trạng thái nghĩa là thành công.")
	}
	return nil
}

type row struct {
	line             int
	ref, providerRef string
	status           string // chữ gốc trong file
	paid             bool
	amount           int64
	bad              string // lý do không đọc được
}

var zaloPrefix = regexp.MustCompile(`^\d{6}_(\d{15})$`)

// rows chuyển bảng thành dòng đối soát theo cách chọn cột.
func (t Table) rows(m Mapping, currency string) []row {
	success := map[string]bool{}
	for _, s := range m.Success {
		success[fold(s)] = true
	}
	out := make([]row, len(t.Rows))
	for i, rec := range t.Rows {
		get := func(c int) string {
			if c < 0 || c >= len(rec) {
				return ""
			}
			return strings.TrimPrefix(strings.TrimSpace(rec[c]), "'") // Excel dùng ' để giữ dạng chữ
		}
		r := row{line: t.Lines[i], ref: get(m.Ref), providerRef: get(m.ProviderRef), status: get(m.Status), paid: true}
		if z := zaloPrefix.FindStringSubmatch(r.ref); z != nil {
			r.ref = z[1]
		}
		if m.Status >= 0 {
			r.paid = success[fold(r.status)]
		}
		var err error
		if r.ref == "" && r.providerRef == "" {
			r.bad = "dòng không có mã giao dịch"
		} else if r.amount, err = parseAmount(get(m.Amount), currency); err != nil {
			r.bad = err.Error()
		}
		out[i] = r
	}
	return out
}

var (
	currencyMarks = strings.NewReplacer("vnd", "", "vnđ", "", "usd", "", "đ", "", "₫", "", "$", "", " ", "", "\u00a0", "", "\u202f", "")
	dotGroups     = regexp.MustCompile(`^(\d{1,3}(?:\.\d{3})+|\d+)(?:,(\d{1,2}))?$`) // 1.234.567,89
	commaGroups   = regexp.MustCompile(`^(\d{1,3}(?:,\d{3})+|\d+)(?:\.(\d{1,2}))?$`) // 1,234,567.89
)

// parseAmount đổi số tiền trong file ra đơn vị nhỏ nhất. Chấp nhận cả kiểu
// 1.234,56 và 1,234.56; dạng không chắc chắn thì báo lỗi thay vì đoán.
func parseAmount(s, currency string) (int64, error) {
	bad := fmt.Errorf("không hiểu số tiền %q", s)
	v := currencyMarks.Replace(fold(s))
	g := dotGroups.FindStringSubmatch(v)
	if g == nil {
		g = commaGroups.FindStringSubmatch(v)
	}
	if g == nil {
		return 0, bad
	}
	digits := strings.NewReplacer(".", "", ",", "").Replace(g[1])
	frac := g[2]
	if currency == "USD" {
		digits += (frac + "00")[:2]
	} else if strings.Trim(frac, "0") != "" {
		return 0, bad // VND không có phần lẻ
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n > 1_000_000_000_000_000 {
		return 0, bad
	}
	return n, nil
}
