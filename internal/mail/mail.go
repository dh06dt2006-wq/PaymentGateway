// Package mail gửi email báo thay đổi nhạy cảm. Tin được audit.Write xếp hàng cùng
// transaction với thay đổi; ở đây chỉ lấy ra gửi.
package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/loop"
)

const (
	keep    = 24 * time.Hour // quá lâu thì tin báo không còn giá trị
	timeout = 30 * time.Second
)

type Config struct {
	Host, Port, User, Password string
	ImplicitTLS                bool
	From                       string
	roots                      *x509.CertPool // nil: theo hệ điều hành
}

// ParseURL đọc smtps://user:pass@host:465 hoặc smtp://user:pass@host:587 (bắt buộc STARTTLS, trừ máy cục bộ).
func ParseURL(raw, from string) (*Config, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "smtp" && u.Scheme != "smtps") {
		return nil, errors.New("SMTP_URL phải có dạng smtps://user:pass@host:465 hoặc smtp://user:pass@host:587")
	}
	if a, err := mail.ParseAddress(from); err != nil || a.Address != from {
		return nil, errors.New("MAIL_FROM phải là một địa chỉ email")
	}
	c := &Config{Host: u.Hostname(), Port: u.Port(), User: u.User.Username(), ImplicitTLS: u.Scheme == "smtps", From: from}
	c.Password, _ = u.User.Password()
	if c.Port == "" {
		c.Port = map[bool]string{true: "465", false: "587"}[c.ImplicitTLS]
	}
	return c, nil
}

func (c *Config) local() bool { return c.Host == "localhost" || c.Host == "127.0.0.1" }

func (c *Config) send(ctx context.Context, to, subject, body string) error {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(c.Host, c.Port))
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(timeout))
	tc := &tls.Config{ServerName: c.Host, RootCAs: c.roots}
	if c.ImplicitTLS {
		conn = tls.Client(conn, tc)
	}
	cl, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return err
	}
	if !c.ImplicitTLS {
		if ok, _ := cl.Extension("STARTTLS"); ok {
			if err := cl.StartTLS(tc); err != nil {
				return err
			}
		} else if !c.local() {
			return errors.New("máy chủ thư không hỗ trợ STARTTLS")
		}
	}
	if c.User != "" {
		if err := cl.Auth(smtp.PlainAuth("", c.User, c.Password, c.Host)); err != nil {
			return err
		}
	}
	if err := cl.Mail(c.From); err != nil {
		return err
	}
	if err := cl.Rcpt(to); err != nil {
		return err
	}
	w, err := cl.Data()
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "From: PaymentGateway <%s>\r\nTo: <%s>\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\n"+
		"Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\nAuto-Submitted: auto-generated\r\n\r\n%s\r\n",
		c.From, to, mime.QEncoding.Encode("utf-8", subject), time.Now().Format(time.RFC1123Z), body) // DotWriter tự đổi \n thành \r\n
	if err := w.Close(); err != nil {
		return err
	}
	cl.Quit() // thư đã được nhận, lỗi lúc chào tạm biệt không đáng gửi lại
	return nil
}

// Run gửi các tin tới hạn cho tới khi ctx bị huỷ. c nil (chưa cấu hình SMTP): chỉ dọn tin cũ.
func Run(ctx context.Context, db *pgxpool.Pool, c *Config, log *slog.Logger) {
	loop.Every(ctx, 15*time.Second, log, loop.Job{Name: "gửi email", Do: func(ctx context.Context) error { return Deliver(ctx, db, c, log) }})
}

// Deliver gửi một lô tin tới hạn.
func Deliver(ctx context.Context, db *pgxpool.Pool, c *Config, log *slog.Logger) error {
	if _, err := db.Exec(ctx, `DELETE FROM mails WHERE created_at < now() - make_interval(secs => $1)`, keep.Seconds()); err != nil || c == nil {
		return err
	}
	type job struct {
		ID                       int64
		Recipient, Subject, Body string
	}
	// Dời giờ trước khi gửi: máy dừng giữa chừng thì tin tự quay lại.
	rows, _ := db.Query(ctx, `UPDATE mails SET attempts=attempts+1, next_attempt_at=now() + make_interval(mins => least(60, 2 ^ least(attempts, 6))::int)
		WHERE id IN (SELECT id FROM mails WHERE next_attempt_at <= now() ORDER BY id LIMIT 20 FOR UPDATE SKIP LOCKED) RETURNING id, recipient, subject, body`)
	jobs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[job])
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if err := c.send(ctx, j.Recipient, j.Subject, j.Body); err != nil {
			log.Warn("chưa gửi được email, sẽ thử lại", "mail", j.ID, "err", err)
			continue
		}
		if _, err := db.Exec(context.WithoutCancel(ctx), `DELETE FROM mails WHERE id=$1`, j.ID); err != nil {
			return err
		}
	}
	return nil
}
