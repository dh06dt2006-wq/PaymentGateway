package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// version được đặt lúc build bản phát hành: -ldflags "-X main.version=v1.2.3".
var version string

func currentVersion() string {
	if version != "" {
		return version
	}
	if b, ok := debug.ReadBuildInfo(); ok {
		for _, s := range b.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 12 {
				return "dev-" + s.Value[:12]
			}
		}
	}
	return "dev"
}

// Các lệnh cho kịch bản cài đặt, sao lưu và nâng cấp ở deploy/private.
var opsCommands = map[string]func(ctx context.Context, cfg config.Config, args []string) error{
	"check":         runCheck,
	"public-key":    publicKey,
	"setup-link":    setupLink,
	"backup-seal":   backupSeal,
	"backup-open":   backupOpen,
	"mark-backup":   markBackup,
	"verify-data":   verifyData,
	"after-restore": afterRestore,
}

func runCheck(ctx context.Context, cfg config.Config, _ []string) error {
	db, err := pgxpool.New(ctx, cfg.DatabaseURL) // không nâng cấp database
	if err != nil {
		return err
	}
	defer db.Close()
	bad := 0
	for _, r := range newChecker(db, cfg).Run(ctx) {
		if r.Level == ops.Bad {
			bad++
		}
		fmt.Printf("%-6s %s: %s\n", r.Mark(), r.Name, r.Detail)
	}
	if bad > 0 {
		return fmt.Errorf("%d mục hỏng", bad)
	}
	return nil
}

func newChecker(db *pgxpool.Pool, cfg config.Config) ops.Checker {
	return ops.Checker{DB: db, Cfg: cfg, Svc: payment.New(db, nil, cfg.Box, cfg.PublicURL, nil)}
}

func setupLink(ctx context.Context, cfg config.Config, _ []string) error {
	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	token, err := account.New(db, cfg.UserKeys).NewSetupToken(ctx)
	if err != nil {
		return err
	}
	fmt.Println(cfg.AdminURL + "/admin/setup?token=" + token)
	fmt.Fprintf(os.Stderr, "Link dùng được một lần, trong %d phút. Đừng gửi cho người khác.\n", int(account.SetupTTL.Minutes()))
	return nil
}

// Bản sao lưu dùng khoá suy ra từ MASTER_KEYS. Bản trung tâm dùng KMS thì sao lưu bằng công cụ của database.
var errNoMaster = errors.New("lệnh này cần MASTER_KEYS")

// publicKey in giá trị MASTER_PUBLIC_KEY cho tiến trình ROLE=admin.
func publicKey(_ context.Context, cfg config.Config, _ []string) error {
	if cfg.Keys == nil {
		return errNoMaster
	}
	fmt.Println(cfg.Keys.PublicKey())
	return nil
}

func backupSeal(_ context.Context, cfg config.Config, _ []string) error {
	if cfg.Keys == nil {
		return errNoMaster
	}
	return cfg.Keys.SealBackup(os.Stdout, os.Stdin, currentVersion(), time.Now())
}

// backupOpen giải mã ra stdout. -info chỉ in lúc tạo, phiên bản và khoá chính đã dùng.
func backupOpen(_ context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("backup-open", flag.ExitOnError)
	info := fs.Bool("info", false, "chỉ in thông tin của bản sao lưu")
	fs.Parse(args)
	if !*info {
		if cfg.Keys == nil {
			return errNoMaster
		}
		_, err := cfg.Keys.OpenBackup(os.Stdout, os.Stdin)
		return err
	}
	b, err := secret.ReadBackupInfo(os.Stdin)
	if err == nil {
		fmt.Println(b.CreatedAt.Format(time.RFC3339), b.Version, b.KeyID)
	}
	return err
}

func timeFlag(fs *flag.FlagSet) *string {
	return fs.String("at", "", "thời điểm của bản sao lưu, dạng 2026-01-02T15:04:05Z")
}

func markBackup(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("mark-backup", flag.ExitOnError)
	at := timeFlag(fs)
	verified := fs.Bool("verified", false, "đã khôi phục thử thành công")
	fs.Parse(args)
	t, err := time.Parse(time.RFC3339, *at)
	if err != nil {
		return err
	}
	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	return ops.MarkBackup(ctx, db, t, *verified)
}

func openNamed(ctx context.Context, cfg config.Config, name string) (*pgxpool.Pool, error) {
	if name == "" {
		return nil, errors.New("thiếu -db, tên database cần xử lý")
	}
	u, err := config.WithDatabase(cfg.DatabaseURL, name)
	if err != nil {
		return nil, err
	}
	return store.Open(ctx, u)
}

func verifyData(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("verify-data", flag.ExitOnError)
	name := fs.String("db", "", "tên database cần kiểm tra")
	fs.Parse(args)
	db, err := openNamed(ctx, cfg, *name)
	if err != nil {
		return err
	}
	defer db.Close()
	s, err := ops.VerifyData(ctx, db, payment.New(db, nil, cfg.Box, cfg.PublicURL, nil), cfg.UserKeys)
	if err != nil {
		return err
	}
	latest := "chưa có giao dịch nào"
	if s.Latest != nil {
		latest = "giao dịch mới nhất lúc " + s.Latest.In(time.FixedZone("ICT", 7*3600)).Format("02/01/2006 15:04")
	}
	fmt.Printf("%d merchant, %d kênh, %d thanh toán, %d giao dịch, %s\n", s.Merchants, s.Channels, s.Payments, s.Transactions, latest)
	return nil
}

func afterRestore(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("after-restore", flag.ExitOnError)
	at := timeFlag(fs)
	name := fs.String("db", "", "tên database vừa khôi phục")
	fs.Parse(args)
	t, err := time.Parse(time.RFC3339, *at)
	if err != nil {
		return err
	}
	db, err := openNamed(ctx, cfg, *name)
	if err != nil {
		return err
	}
	defer db.Close()
	paused, err := ops.AfterRestore(ctx, db, t)
	if err == nil {
		fmt.Printf("đã tạm dừng %d lịch trừ thẻ và huỷ mọi phiên đăng nhập\n", paused)
	}
	return err
}
