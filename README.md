# PaymentGateway

Dịch vụ Go nối nhiều cổng thanh toán / ví điện tử vào một API nạp tiền duy nhất, cho nhiều merchant tách biệt.

Tài liệu: [Đặc tả](docs/SPEC.md) · [Thiết kế kỹ thuật](docs/TECHNICAL_DESIGN.md)

## Tiến độ

- [x] **M1 Lõi**: nhiều merchant, mã hoá key, quyết toán, sổ cái, bộ quét, API, cổng giả lập
- [ ] **M2 Cổng**: VNPay, MoMo, ZaloPay, payOS, Stripe
- [x] **M3 Quản trị**: phân quyền, cấu hình kênh, lịch sử giao dịch, duyệt lệch tiền, nhật ký
- [x] **M4 Đối soát**: qua API (thủ công và hằng ngày) và file CSV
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

bin/server create-admin -email ban@example.com       # in mật khẩu một lần
bin/server serve                                      # mở http://localhost:8080/admin/
```

Trong giao diện: tạo merchant, thêm kênh, tạo API key. Có thể làm bằng dòng lệnh thay thế:

```sh
bin/server create-merchant -code shop-a -name 'Shop A'
bin/server create-api-key  -merchant shop-a -name backend          # in ra API key
echo '{"secret":"doi-khoa-nay"}' | bin/server create-channel \
  -merchant shop-a -code mock-main -provider mock -min 1000 -max 50000000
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
| `RECON_DAILY_AT` | | Giờ đối soát hằng ngày theo giờ Việt Nam, mặc định `01:00`; `off` để tắt |
| `ENABLE_MOCK` | | `true` để bật cổng giả lập |

**Đổi khoá chính**: đặt `MASTER_KEYS="k2:<mới>,k1:<cũ>"` cho **mọi** bản đang chạy, khởi động lại, chạy `bin/server rotate-keys`, sau đó mới bỏ `k1`.

## Quyền

| Vai trò | Được làm |
|---|---|
| Quản trị nền tảng | Tạo, khoá merchant và tài khoản; toàn quyền mọi merchant |
| Quản trị | Cấu hình kênh, API key, thành viên, duyệt lệch tiền, xem nhật ký |
| Vận hành | Xem giao dịch, đồng bộ với cổng, chạy và xử lý đối soát |
| Người xem | Xem và xuất giao dịch, xem kết quả đối soát |

Giới hạn đăng nhập sai (10 lần trong 15 phút) tính theo email và IP kết nối, trong bộ nhớ của từng tiến trình. Sau reverse proxy, mọi người dùng chung IP của proxy nên giới hạn thực tế chỉ theo email.

## Đối soát

- **Qua API**: hỏi cổng từng giao dịch trong kỳ. Lượt hằng ngày chạy cho **ngày hôm qua**; nếu máy chủ dừng nhiều ngày, các ngày cũ hơn phải chạy tay.
- **Qua file**: tải CSV (UTF-8, tối đa 10 MB), kiểm tra cột được đoán sẵn và giá trị trạng thái nghĩa là thành công, rồi chạy. Kỳ được chọn phải đúng với kỳ của file.
- Đối soát chỉ báo chênh lệch, không tự sửa số dư. File gốc được lưu cùng lượt đối soát.

## Kiểm thử

```sh
TEST_DATABASE_URL='postgres://postgres@localhost:5432/postgres' go test -race ./...
```

Test tạo và xoá database riêng (`pgw_test_*`). Không đặt biến này thì test tích hợp bị bỏ qua.
