package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// fakeSMTP nhận thư trên máy cục bộ; reject thì từ chối người nhận.
func fakeSMTP(t *testing.T, reject *bool) (addr string, got chan string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got = make(chan string, 10)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			r := bufio.NewReader(c)
			fmt.Fprint(c, "220 x\r\n")
			for data, body := false, ""; ; {
				line, err := r.ReadString('\n')
				if err != nil {
					break
				}
				switch {
				case data && line == ".\r\n":
					data = false
					got <- body
					fmt.Fprint(c, "250 ok\r\n")
				case data:
					body += line
				case strings.HasPrefix(line, "DATA"):
					data = true
					fmt.Fprint(c, "354 go\r\n")
				case strings.HasPrefix(line, "RCPT") && *reject:
					fmt.Fprint(c, "451 later\r\n")
				default:
					fmt.Fprint(c, "250 ok\r\n")
				}
			}
			c.Close()
		}
	}()
	return l.Addr().String(), got
}

func TestDeliver(t *testing.T) {
	db := testdb.New(t)
	ctx, log := store.System(context.Background()), slog.New(slog.DiscardHandler)
	reject := true
	addr, got := fakeSMTP(t, &reject)
	c, err := ParseURL("smtp://"+addr, "pay@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO mails (recipient, subject, body, created_at) VALUES ('cu@example.com','x','x', now() - interval '2 days'), ('a@example.com','API key mới','Dòng 1'||chr(10)||'.Dòng 2', now())`); err != nil {
		t.Fatal(err)
	}
	left := func() (n int) {
		if err := db.QueryRow(ctx, `SELECT count(*) FROM mails`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := Deliver(context.Background(), db, c, log); err != nil || left() != 1 {
		t.Fatal("lỗi gửi thì giữ lại, tin quá cũ thì bỏ", err, left())
	}
	reject = false
	if Deliver(context.Background(), db, c, log); len(got) != 0 {
		t.Error("chưa tới giờ thử lại")
	}
	if _, err := db.Exec(ctx, `UPDATE mails SET next_attempt_at=now()`); err != nil {
		t.Fatal(err)
	}
	if err := Deliver(context.Background(), db, c, log); err != nil || left() != 0 {
		t.Fatal(err, left())
	}
	if m := <-got; !strings.Contains(m, "To: <a@example.com>\r\n") || !strings.Contains(m, "Subject: =?utf-8?q?") || !strings.Contains(m, "Dòng 1\r\n..Dòng 2") {
		t.Error(m)
	}
	for _, bad := range [][2]string{{"http://x", "a@b.c"}, {"smtp://", "a@b.c"}, {"smtp://x", "Tên <a@b.c>"}, {"smtp://x", ""}} {
		if _, err := ParseURL(bad[0], bad[1]); err == nil {
			t.Error("phải từ chối", bad)
		}
	}
	if c, err := ParseURL("", ""); c != nil || err != nil {
		t.Error("không cấu hình thì tắt")
	}
}

// Máy chủ thư từ xa không có TLS: không gửi mật khẩu hay nội dung ở dạng rõ.
func TestRefusePlaintext(t *testing.T) {
	c := &Config{Host: "::ffff:127.0.0.1", User: "u", Password: "p", From: "a@b.c"}
	reject := false
	addr, got := fakeSMTP(t, &reject)
	_, c.Port, _ = net.SplitHostPort(addr)
	if err := c.send(store.System(context.Background()), "x@y.z", "s", "b"); err == nil || !strings.Contains(err.Error(), "STARTTLS") || len(got) != 0 {
		t.Error("phải từ chối", err)
	}
}

// scripted là máy chủ thư trả lời theo kịch bản: mỗi lệnh ứng với một dòng, "" là ngắt kết nối. cert khác nil thì có TLS.
func scripted(t *testing.T, cert *tls.Certificate, implicit bool, answers map[string]string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		secure := func() {
			c = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*cert}})
		}
		if implicit {
			secure()
		}
		if answers["chào"] == "" {
			return
		}
		fmt.Fprint(c, answers["chào"])
		r := bufio.NewReader(c)
		for data := false; ; {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			key := strings.ToUpper(strings.Fields(line + " -")[0])
			if data && line != ".\r\n" {
				continue
			}
			a, ok := answers[key]
			switch {
			case !ok && key == "STARTTLS":
				a = "220 go\r\n"
			case !ok && key == "DATA":
				a = "354 go\r\n"
			case !ok:
				a = "250 ok\r\n"
			case a == "":
				return
			}
			data = key == "DATA" && a[0] == '3'
			fmt.Fprint(c, a)
			if key == "STARTTLS" && a[0] == '2' {
				secure()
				r = bufio.NewReader(c)
			}
		}
	}()
	return l.Addr().String()
}

func TestSendTLS(t *testing.T) {
	t.Parallel()
	web := httptest.NewTLSServer(nil)
	defer web.Close()
	cert := web.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(web.Certificate())
	const hi, tlsOK = "220 x\r\n", "250-x\r\n250-STARTTLS\r\n250 AUTH PLAIN\r\n"
	for name, c := range map[string]struct {
		scheme  string
		answers map[string]string
		trust   bool
		want    string // rỗng: gửi được
	}{
		"smtps có đăng nhập":       {"smtps", map[string]string{"chào": hi, "EHLO": tlsOK, "AUTH": "235 ok\r\n"}, true, ""},
		"STARTTLS có đăng nhập":    {"smtp", map[string]string{"chào": hi, "EHLO": tlsOK, "AUTH": "235 ok\r\n"}, true, ""},
		"chứng chỉ không đáng tin": {"smtp", map[string]string{"chào": hi, "EHLO": tlsOK}, false, "certificate"},
		"sai mật khẩu":             {"smtps", map[string]string{"chào": hi, "EHLO": tlsOK, "AUTH": "535 sai\r\n"}, true, "535"},
		"không chào":               {"smtps", map[string]string{}, true, "EOF"},
		"từ chối người gửi":        {"smtps", map[string]string{"chào": hi, "EHLO": tlsOK, "AUTH": "235 ok\r\n", "MAIL": "550 cấm\r\n"}, true, "550"},
		"từ chối nội dung":         {"smtps", map[string]string{"chào": hi, "EHLO": tlsOK, "AUTH": "235 ok\r\n", "DATA": "451 đầy\r\n"}, true, "451"},
		"hỏng lúc nhận":            {"smtps", map[string]string{"chào": hi, "EHLO": tlsOK, "AUTH": "235 ok\r\n", ".": "452 đầy\r\n"}, true, "452"},
	} {
		t.Run(name, func(t *testing.T) {
			addr := scripted(t, &cert, c.scheme == "smtps", c.answers)
			cfg, err := ParseURL(c.scheme+"://u:p@"+addr, "a@b.vn")
			if err != nil {
				t.Fatal(err)
			}
			if c.trust {
				cfg.roots = roots
			}
			err = cfg.send(t.Context(), "x@y.vn", "s", "b")
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Error(err)
			}
		})
	}
	if err := (&Config{Host: "127.0.0.1", Port: "1", From: "a@b.vn"}).send(t.Context(), "x@y.vn", "s", "b"); err == nil {
		t.Error("không có máy chủ thư mà vẫn báo đã gửi")
	}
	if c, err := ParseURL("smtps://x.vn", "a@b.vn"); err != nil || c.Port != "465" {
		t.Error(c, err)
	}
}

func TestDeliverFaults(t *testing.T) {
	t.Parallel()
	db := testdb.New(t)
	ctx := store.System(context.Background())
	accept := false
	addr, _ := fakeSMTP(t, &accept)
	c, err := ParseURL("smtp://"+addr, "pay@example.com")
	if err != nil {
		t.Fatal(err)
	}
	testdb.Retry(t, ctx, func(ctx context.Context) error {
		if _, err := db.Exec(store.System(context.Background()), `INSERT INTO mails (recipient, subject, body) VALUES ('a@example.com','x','x')`); err != nil {
			t.Fatal(err)
		}
		return Deliver(ctx, db, c, slog.New(slog.DiscardHandler))
	})
	done, cancel := context.WithCancel(ctx)
	time.AfterFunc(50*time.Millisecond, cancel)
	Run(done, db, nil, slog.New(slog.DiscardHandler)) // không cấu hình thư: chỉ dọn, và dừng khi được bảo
}
