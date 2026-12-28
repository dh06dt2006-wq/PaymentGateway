package admin

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
)

func today() string { return time.Now().In(vnTime).Format("2006-01-02") }

func (b *browser) upload(merchant, csv string) (string, string) {
	b.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range map[string]string{"channel": "main", "from": today(), "to": today()} {
		w.WriteField(k, v)
	}
	f, _ := w.CreateFormFile("file", "doi-soat.csv")
	f.Write([]byte(csv))
	w.Close()
	res, err := b.c.Post(b.url+"/admin/m/"+merchant+"/recon/file", w.FormDataContentType(), &buf)
	b.must(err)
	path := res.Request.URL.Path
	_, body := b.read(res, nil)
	return path, body
}

// finish chờ các lượt nền xong rồi trả lượt mới nhất và số chênh lệch theo loại.
func (e *env) finish(merchant string) (recon.Run, map[string]int) {
	e.Helper()
	for range 200 {
		runs, err := e.rec.Runs(e.ctx, e.ids[merchant], 0, 1)
		e.must(err)
		if runs[0].Status != "running" {
			items, err := e.rec.Items(e.ctx, e.ids[merchant], runs[0].ID, 0, 1000)
			e.must(err)
			kinds := map[string]int{}
			for _, i := range items {
				kinds[i.Kind]++
			}
			return runs[0], kinds
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.Fatal("đối soát không kết thúc")
	return recon.Run{}, nil
}

// Tiêu chí nghiệm thu 6.
func TestReconFile(t *testing.T) {
	e := setup(t)
	b := e.login(account.Operator)
	ref := map[string]string{}
	for _, n := range []string{"khop", "lech-tien", "chua-cong", "thieu-cong", "trung", "that-bai", "theo-ma-cong"} {
		ref[n] = e.topup("a", n, 10_000)
	}
	other := e.topup("b", "x", 10_000)
	for _, n := range []string{"khop", "lech-tien", "thieu-cong", "trung", "theo-ma-cong"} {
		e.pay("a", ref[n], 10_000, "VND")
	}
	line := func(r, p, amount, st string) string { return fmt.Sprintf("%s;%s;%s;%s\n", r, p, amount, st) }
	path, body := b.upload("a", "Mã đơn hàng;Mã giao dịch;Số tiền;Trạng thái\n"+
		line(ref["khop"], "P1", "10.000", "OK")+
		line(ref["lech-tien"], "P2", "9.000", "OK")+
		line(ref["chua-cong"], "P3", "10.000", "OK")+
		line(ref["trung"], "P4", "10.000", "FAIL")+ // lần thử lỗi trước đó: không phải trùng
		line(ref["trung"], "P5", "10.000", "OK")+
		line(ref["trung"], "P6", "10.000", "OK")+
		line(ref["that-bai"], "P7", "10.000", "FAIL")+
		line("", "MOCKTXN-"+ref["theo-ma-cong"], "10.000", "OK")+
		line("999", "P8", "10.000", "OK")+
		line("998", "P9", "10.000", "FAIL")+
		line(other, "P10", "10.000", "OK")+ // của merchant khác: với a là không có
		line("997", "P11", "mười nghìn", "OK"))
	if !strings.Contains(body, "Chọn cột") || !strings.Contains(body, "<code>FAIL</code>") {
		t.Fatal(path, body)
	}
	if code, body := b.post(path+"/start", "ref", "0", "provider_ref", "1", "amount", "-1", "status", "3", "success", "ok"); code != 400 || !strings.Contains(body, "Cần chọn cột số tiền") {
		t.Error(code, body)
	}
	if code, _ := b.post(path+"/start", "ref", "0", "provider_ref", "1", "amount", "2", "status", "-9", "success", "ok"); code != 400 {
		t.Error("chấp nhận cột bịa", code)
	}
	b.post(path+"/start", "ref", "0", "provider_ref", "1", "amount", "2", "status", "3", "success", "ok")
	run, kinds := e.finish("a")
	want := map[string]int{recon.KindAmount: 1, recon.KindStatus: 1, recon.KindMissingProvider: 1, recon.KindDuplicate: 1, recon.KindMissingLocal: 2, recon.KindBadRow: 1}
	if run.Status != "done" || !maps.Equal(kinds, want) || run.Matched != 4 || run.Skipped != 2 || run.LocalAmount != 50_000 || run.ProviderAmount != 79_000 {
		t.Errorf("%+v\n%v", run, kinds)
	}
	e.check("a", ref["chua-cong"], "pending", 50_000) // đối soát không tự cộng tiền

	_, body = b.get(path)
	item := regexp.MustCompile(`/recon/\d+/items/\d+`).FindString(body)
	if _, body := b.post("/admin/m/a"+item, "note", "đã báo cổng"); !strings.Contains(body, "đã báo cổng") {
		t.Error(body)
	}
	if code, _ := b.post("/admin/m/a"+item, "note", "lần hai"); code != 400 {
		t.Error("xử lý được hai lần", code)
	}
	if run, _ := e.finish("a"); run.Open != run.Issues-1 {
		t.Error(run.Open, run.Issues)
	}
	if code, _ := b.post(path+"/start", "ref", "0", "amount", "2"); code != 400 {
		t.Error("chạy lại được lượt đã xong", code)
	}
}

func TestReconAPIAndDaily(t *testing.T) {
	e := setup(t)
	b := e.login(account.Operator)
	set := func(id string, s gateway.Status, amount int64) string {
		r := e.topup("a", id, 1000)
		e.mock.SetStatus(r, s, amount)
		return r
	}
	set("cho", gateway.StatusPending, 1000)
	lost := set("mat-webhook", gateway.StatusPaid, 1000)
	e.pay("a", set("khop", gateway.StatusPaid, 1000), 1000, "VND")
	e.pay("a", set("cong-khong-nhan", gateway.StatusFailed, 1000), 1000, "VND")
	e.pay("a", set("khac-tien", gateway.StatusPaid, 900), 1000, "VND")
	_, body := b.post("/admin/m/a/recon/api", "channel", "main", "from", today(), "to", today())
	if !strings.Contains(body, "Đối soát") {
		t.Fatal(body)
	}
	run, kinds := e.finish("a")
	if run.Status != "done" || run.Matched != 2 || !maps.Equal(kinds, map[string]int{recon.KindStatus: 2, recon.KindAmount: 1}) || run.LocalAmount != 3000 || run.ProviderAmount != 2900 {
		t.Errorf("%+v %v", run, kinds)
	}
	e.check("a", lost, "pending", 3000)
	for _, d := range [][2]string{{"2026-01-01", "2026-03-01"}, {"2026-01-02", "2026-01-01"}, {"", ""}} {
		if code, _ := b.post("/admin/m/a/recon/api", "channel", "main", "from", d[0], "to", d[1]); code != 400 {
			t.Error("chấp nhận kỳ", d, code)
		}
	}

	// Lịch hằng ngày: chưa tới giờ thì không chạy, tới giờ chạy đúng một lần cho hôm qua.
	y, m, d := time.Now().In(vnTime).Date()
	midnight := time.Date(y, m, d+1, 0, 0, 0, 0, vnTime)
	count := func() (n int) {
		e.must(e.db.QueryRow(e.ctx, `SELECT count(*) FROM recon_runs WHERE trigger='daily'`).Scan(&n))
		return n
	}
	e.must(e.rec.Tick(context.Background(), midnight.Add(59*time.Minute), time.Hour))
	e.must(e.rec.Tick(context.Background(), midnight.Add(2*time.Hour), -1))
	if n := count(); n != 0 {
		t.Error("chạy sai giờ", n)
	}
	for range 3 {
		e.must(e.rec.Tick(context.Background(), midnight.Add(2*time.Hour), time.Hour))
		e.finish("a")
	}
	if n := count(); n != 1 { // merchant b không có giao dịch
		t.Error("số lượt hằng ngày", n)
	}
	// Lượt treo (máy chủ chết giữa chừng) được giải phóng và chạy lại.
	_, err := e.db.Exec(e.ctx, `UPDATE recon_runs SET status='running', heartbeat_at=now()-interval '1 hour' WHERE trigger='daily'`)
	e.must(err)
	e.must(e.rec.Tick(context.Background(), midnight.Add(2*time.Hour), time.Hour))
	if run, _ := e.finish("a"); run.Trigger != "daily" || run.Status != "done" || count() != 2 {
		t.Errorf("%+v %d", run, count())
	}
}

func TestReconPermissions(t *testing.T) {
	e := setup(t)
	e.topup("a", "r", 1000)
	op, viewer := e.login(account.Operator), e.login(account.Viewer)
	path, _ := op.upload("a", "ref,amount\n1,1000\n")
	if p, _ := viewer.upload("a", "ref,amount\n1,1000\n"); strings.Contains(p, "/recon/1") || strings.Contains(p, "/recon/2") {
		t.Error("người xem tải được file", p)
	}
	for _, c := range []struct {
		b      *browser
		method string
		path   string
		want   int
	}{
		{viewer, "GET", "/admin/m/a/recon", 200}, {viewer, "GET", path, 200}, {viewer, "POST", path + "/start", 403},
		{viewer, "POST", "/admin/m/a/recon/api", 403}, {op, "GET", "/admin/m/b/recon", 404}, {op, "POST", "/admin/m/b/recon/api", 404},
	} {
		var code int
		if c.method == "GET" {
			code, _ = c.b.get(c.path)
		} else {
			code, _ = c.b.post(c.path)
		}
		if code != c.want {
			t.Errorf("%s %s: %d, muốn %d", c.method, c.path, code, c.want)
		}
	}
	// Lượt của merchant a không mở được qua merchant b, kể cả với quản trị nền tảng.
	if code, _ := e.login("").get(strings.Replace(path, "/m/a/", "/m/b/", 1)); code != http.StatusNotFound {
		t.Error(code)
	}
	if _, body := op.upload("a", strings.Repeat("a,b\n", 3<<20)); !strings.Contains(body, "10 MB") {
		t.Error("nhận file quá lớn")
	}
}
