# PaymentGateway

Dịch vụ Go nối nhiều cổng thanh toán / ví điện tử vào một API nạp tiền duy nhất, cho nhiều merchant tách biệt.

Tài liệu: [Đặc tả](docs/SPEC.md) · [Thiết kế kỹ thuật](docs/TECHNICAL_DESIGN.md)

## Tiến độ

- [x] **M1 Lõi**: nhiều merchant, mã hoá key, quyết toán, sổ cái, bộ quét, API, cổng giả lập
- [ ] **M2 Cổng**: VNPay, MoMo, ZaloPay, payOS, Stripe
- [ ] **M3 Quản trị**: giao diện cấu hình, lịch sử giao dịch, duyệt lệch tiền
- [ ] **M4 Đối soát**: qua API và file CSV
- [ ] **M5 Sẵn sàng chạy**: webhook gửi đi, Docker, sandbox thật

Hiện chỉ có cổng giả lập, **chưa nhận được tiền thật**.

## Chạy thử

Cần Go 1.27 và PostgreSQL 16. Schema tự tạo khi khởi động.

```sh
export DATABASE_URL='postgres://user:pass@localhost:5432/paymentgateway'
export MASTER_KEYS="k1:$(openssl rand -base64 32)"   # lưu lại, mất khoá là mất mọi key đã nhập
export PUBLIC_URL='http://localhost:8080'
export ENABLE_MOCK=true
go build -o bin/server ./cmd/server

bin/server create-merchant -code shop-a -name 'Shop A'
bin/server create-api-key  -merchant shop-a -name backend          # in ra API key
echo '{"secret":"doi-khoa-nay"}' | bin/server create-channel \
  -merchant shop-a -code mock-main -provider mock -min 1000 -max 50000000
bin/server serve
```

```sh
curl localhost:8080/api/v1/topups -H "Authorization: Bearer $API_KEY" -d '{
  "request_id":"order-1", "account_ref":"user-42", "channel":"mock-main", "amount":100000}'
```

Mở `pay_url` để giả lập thanh toán, rồi xem số dư tại `/api/v1/wallets/user-42`.

## Cấu hình

| Biến | Bắt buộc | Ý nghĩa |
|---|:-:|---|
| `DATABASE_URL` | ✓ | PostgreSQL |
| `MASTER_KEYS` | ✓ | `id:base64(32 byte)`, cách nhau bằng dấu phẩy; khoá đầu dùng để mã hoá |
| `PUBLIC_URL` | ✓ | URL công khai để cổng gọi webhook |
| `LISTEN_ADDR` | | Mặc định `:8080` |
| `APP_ENV` | | `production` bắt buộc HTTPS và cấm cổng giả lập |
| `ENABLE_MOCK` | | `true` để bật cổng giả lập |

**Đổi khoá chính**: đặt `MASTER_KEYS="k2:<mới>,k1:<cũ>"` cho **mọi** bản đang chạy, khởi động lại, chạy `bin/server rotate-keys`, sau đó mới bỏ `k1`.

## Kiểm thử

```sh
TEST_DATABASE_URL='postgres://postgres@localhost:5432/postgres' go test -race ./...
```

Test tạo và xoá database riêng (`pgw_test_*`). Không đặt biến này thì test tích hợp bị bỏ qua.
