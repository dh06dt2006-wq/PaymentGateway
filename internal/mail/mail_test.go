package mail

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"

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
	c := &Config{Host: "localhost.", User: "u", Password: "p", From: "a@b.c"}
	reject := false
	addr, got := fakeSMTP(t, &reject)
	_, c.Port, _ = net.SplitHostPort(addr)
	if err := c.send(store.System(context.Background()), "x@y.z", "s", "b"); err == nil || len(got) != 0 {
		t.Error("phải từ chối", err)
	}
}
