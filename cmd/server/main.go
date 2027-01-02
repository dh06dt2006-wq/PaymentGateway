// Command server chạy PaymentGateway và các lệnh quản trị.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
)

const usage = `Cách dùng: server [lệnh]
  serve            chạy dịch vụ (mặc định)
  check            tự kiểm tra cấu hình, database, khoá chính, đường mạng
  setup-link       in link thiết lập lần đầu, khi chưa có tài khoản nào
  create-admin     -email; tạo quản trị nền tảng, in mật khẩu một lần
  reset-password   -email; in mật khẩu mới một lần
  reset-2fa        -email; gỡ xác thực hai bước khi mất điện thoại
  create-merchant  -code -name [-email]; email là tài khoản có quyền Quản trị ở merchant này
  add-member       -merchant -email; cho tài khoản quyền Quản trị ở merchant
  create-api-key   -merchant -name [-scopes] [-daily-limit VND=…,USD=…] [-refund-limit VND=…] [-ips] [-days] [-bearer]
  create-channel   -merchant -code -provider -currency -min -max [-name]; cấu hình JSON đọc từ stdin
  set-webhook      -merchant -url; lần đầu in ra khoá ký webhook
  set-origins      -merchant -origins https://shop.example,…; tên miền khách được quay về
  conformance      -app -webhook [-listen] [-base] [-quiet]; kiểm tra một plugin bằng core giả, không cần database
  healthcheck      kiểm tra dịch vụ đang chạy trên máy này
  rotate-keys      bọc lại khoá của mọi merchant bằng khoá đầu tiên trong MASTER_KEYS, hoặc bằng KMS_URL
  replace-key      -merchant; đổi khoá riêng của một merchant khi nghi bị lộ
  public-key       in MASTER_PUBLIC_KEY cho tiến trình ROLE=admin
  version          in phiên bản
Dùng bởi kịch bản sao lưu ở deploy/private:
  backup-seal, backup-open [-info], mark-backup, verify-data, after-restore`

// cli là một lần chạy một lệnh.
type cli struct {
	ctx         context.Context
	in          io.Reader
	out, errOut io.Writer // kết quả ra out để kịch bản đọc; lời nhắc cho người ra errOut
	args        []string
	flags       *flag.FlagSet
	cfg         config.Config // có sau load
	log         *slog.Logger
}

var commands = map[string]func(c *cli) error{
	"serve":           serve,
	"healthcheck":     healthcheck,
	"conformance":     runConformance,
	"version":         func(c *cli) error { fmt.Fprintln(c.out, currentVersion()); return nil },
	"create-admin":    createAdmin,
	"reset-password":  resetPassword,
	"reset-2fa":       resetTOTP,
	"create-merchant": createMerchant,
	"add-member":      addMember,
	"create-api-key":  createAPIKey,
	"create-channel":  createChannel,
	"set-webhook":     setWebhook,
	"set-origins":     setOrigins,
	"rotate-keys":     rotateKeys,
	"replace-key":     replaceKey,
	"check":           runCheck,
	"public-key":      publicKey,
	"setup-link":      setupLink,
	"backup-seal":     backupSeal,
	"backup-open":     backupOpen,
	"mark-backup":     markBackup,
	"verify-data":     verifyData,
	"after-restore":   afterRestore,
}

var exit = os.Exit // bài thử thay

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "lỗi:", err)
		exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	name := "serve"
	if len(args) > 0 {
		name, args = args[0], args[1:]
	}
	do, ok := commands[name]
	if !ok {
		return errors.New(usage)
	}
	c := &cli{ctx: ctx, in: in, out: out, errOut: errOut, args: args, flags: flag.NewFlagSet(name, flag.ContinueOnError), log: slog.New(slog.NewJSONHandler(errOut, nil))}
	c.flags.SetOutput(errOut)
	if err := do(c); !errors.Is(err, flag.ErrHelp) {
		return err
	}
	return nil
}

// load đọc tham số dòng lệnh rồi cấu hình từ biến môi trường.
func (c *cli) load() (err error) {
	if err = c.flags.Parse(c.args); err == nil {
		c.cfg, err = config.Load()
	}
	return err
}

// version được đặt lúc build bản phát hành: -ldflags "-X main.version=v1.2.3".
var version string

func currentVersion() string {
	b, _ := debug.ReadBuildInfo()
	return versionOf(version, b)
}

func versionOf(release string, b *debug.BuildInfo) string {
	if release != "" {
		return release
	}
	if b != nil {
		for _, s := range b.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 12 {
				return "dev-" + s.Value[:12]
			}
		}
	}
	return "dev"
}
