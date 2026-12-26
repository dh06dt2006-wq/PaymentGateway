# PaymentGateway

Dịch vụ Go nối nhiều cổng thanh toán / ví điện tử vào một API nạp tiền duy nhất, cho nhiều merchant tách biệt.

Tài liệu: [Đặc tả](docs/SPEC.md) · [Thiết kế kỹ thuật](docs/TECHNICAL_DESIGN.md) · [Kế hoạch plugin](docs/PLUGIN_PLAN.md)

## Tiến độ

- [x] **M1 Lõi**: nhiều merchant, mã hoá key, quyết toán, sổ cái, bộ quét, API, cổng giả lập
- [x] **M2 Cổng**: payOS (đã đối chiếu tài liệu và SDK chính thức, chưa thử với tài khoản thật), VNPAY (đã đối chiếu tài liệu chính thức, chưa thử với sandbox), MoMo (đối chiếu một phần, chưa thử với MoMo), ZaloPay (đã đối chiếu tài liệu chính thức, chưa tạo được đơn thử thật), Stripe (đã đối chiếu tài liệu và SDK chính thức, chưa thử với tài khoản thật)
- [x] **M3 Quản trị**: phân quyền, cấu hình kênh, lịch sử giao dịch, duyệt lệch tiền, nhật ký
- [x] **M4 Đối soát**: qua API (thủ công và hằng ngày) và file CSV
- [x] **M6 Tự động nạp**: lưu thẻ, nạp định kỳ, nạp khi số dư dưới ngưỡng, trừ số dư (hiện chỉ có Stripe, chưa thử với tài khoản thật)
- [ ] **M5 Sẵn sàng chạy**: ~~webhook gửi đi~~, ~~Docker~~, thử với tài khoản thật của từng cổng

**Chưa có cổng nào được kiểm chứng với tiền thật.** Hãy thử một khoản nhỏ trước khi dùng.

## Chạy thử

Schema tự tạo khi khởi động.

### Bằng Docker

```sh
cp .env.example .env          # rồi điền POSTGRES_PASSWORD và MASTER_KEYS theo hướng dẫn trong file
docker compose up -d --build --wait
docker compose exec app /server create-admin -email ban@example.com   # in mật khẩu một lần
```

Mở http://localhost:8080/admin/. Cổng 8080 chỉ mở trên máy chạy Docker. Khi đưa ra ngoài, đặt sau reverse proxy HTTPS, đặt `PUBLIC_URL=https://…`, `APP_ENV=production` và bỏ `ENABLE_MOCK`.

`docker compose down` giữ dữ liệu; thêm `-v` là **xoá luôn database**.

### Bằng Go

Cần Go 1.27 và PostgreSQL 16.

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
| `APP_ENV` | | `production` bắt buộc HTTPS, cấm cổng giả lập và cấm địa chỉ thử của VNPAY, MoMo, ZaloPay và khoá thử của Stripe |
| `RECON_DAILY_AT` | | Giờ đối soát hằng ngày theo giờ Việt Nam, mặc định `01:00`; `off` để tắt |
| `WEBHOOK_ALLOW_PRIVATE` | | `true` cho phép webhook gửi tới `http` và mạng nội bộ. Chỉ bật khi tin cậy mọi quản trị merchant |
| `ENABLE_MOCK` | | `true` để bật cổng giả lập |

**Đổi khoá chính**: đặt `MASTER_KEYS="k2:<mới>,k1:<cũ>"` cho **mọi** bản đang chạy, khởi động lại, chạy `bin/server rotate-keys`, sau đó mới bỏ `k1`.

## Quyền

| Vai trò | Được làm |
|---|---|
| Quản trị nền tảng | Tạo, khoá merchant và tài khoản; toàn quyền mọi merchant |
| Quản trị | Cấu hình kênh, API key, webhook, thành viên, duyệt lệch tiền, hoàn lần trừ số dư, xem nhật ký |
| Vận hành | Xem giao dịch, đồng bộ với cổng, chạy và xử lý đối soát, gửi lại webhook |
| Người xem | Xem và xuất giao dịch, xem và xuất lịch sử số dư, xem kết quả đối soát |

Giới hạn đăng nhập sai (10 lần trong 15 phút) tính theo email và IP kết nối, trong bộ nhớ của từng tiến trình. Sau reverse proxy, mọi người dùng chung IP của proxy nên giới hạn thực tế chỉ theo email.

## Nối payOS

1. Trong trang quản trị payOS, tạo kênh thanh toán và lấy Client ID, API Key, Checksum Key.
2. Trong app: **Kênh thanh toán** → chọn payOS → nhập ba giá trị trên.
3. Mở lại kênh vừa tạo, chép **URL webhook** và dán vào kênh thanh toán ở trang payOS. payOS gọi thử ngay lúc lưu, nên `PUBLIC_URL` phải là địa chỉ HTTPS truy cập được từ Internet.
4. payOS **không có môi trường thử riêng**, nên hãy nạp một khoản tiền thật nhỏ rồi kiểm tra số dư và tab **Đối soát**.

- Nội dung chuyển khoản là 9 số cuối của mã giao dịch.
- Khách chuyển thiếu thì giao dịch vào "Cần kiểm tra" với **tổng** đã nhận. Nếu khách chuyển bù, tổng được cập nhật; người duyệt nên bấm "Đồng bộ với cổng" trước khi duyệt. Với tài khoản liên kết VietQR Pro, theo payOS, ngân hàng sẽ từ chối hoặc **hoàn tiền** khi khách chuyển sai số, nên phải kiểm tra tiền còn trong tài khoản rồi mới duyệt.
- Mỗi kênh payOS chỉ dùng cho một kênh trong app, vì payOS chỉ gọi về một URL.

## Nối VNPAY

1. Đăng ký tài khoản thử ở `https://pay.vnpaytest.vn/dev-registration`. VNPAY cấp TmnCode và HashSecret.
2. Trong app: **Kênh thanh toán** → chọn VNPAY → nhập hai giá trị trên và hai URL. URL của môi trường thử có ghi sẵn dưới ô nhập; URL của môi trường thật do VNPAY cấp khi nghiệm thu.
3. Mở lại kênh, chép **URL webhook** và khai báo làm **IPN URL** với VNPAY. Địa chỉ này phải là HTTPS truy cập được từ Internet.
4. Nạp thử bằng thẻ test của VNPAY rồi kiểm tra số dư.

- Địa chỉ sandbox chỉ dùng được khi **không** đặt `APP_ENV=production`, để tiền thử không bị cộng như tiền thật. Hãy thử trên một bản cài riêng.
- Mã `07` (ngân hàng đã trừ tiền nhưng VNPAY nghi ngờ gian lận): app không cộng tiền và để giao dịch chờ. Xử lý trong trang quản trị của VNPAY, sau đó mở giao dịch và bấm "Đồng bộ với cổng".
- Khách không mở trang thanh toán thì VNPAY báo không có giao dịch; app để giao dịch tự hết hạn.

## Nối MoMo

1. Lấy **Partner Code**, **Access Key** và **Secret Key** trong trang MoMo dành cho doanh nghiệp.
2. Trong app: **Kênh thanh toán** → chọn MoMo → nhập ba giá trị trên và địa chỉ API (có ghi sẵn dưới ô nhập).
3. Không cần khai báo webhook: app gửi URL nhận kết quả kèm mỗi giao dịch. `PUBLIC_URL` phải là HTTPS truy cập được từ Internet.
4. Nạp thử một khoản rồi kiểm tra số dư.

- Địa chỉ thử chỉ dùng được khi **không** đặt `APP_ENV=production`. Hãy thử trên một bản cài riêng.
- Đặt mức tối thiểu và tối đa của kênh theo hợp đồng với MoMo. Ngoài mức cho phép thì MoMo từ chối và lý do nằm trong chi tiết giao dịch.
- Mã `9000` (MoMo giữ tiền nhưng chưa thu): app không cộng tiền. Mỗi giao dịch app đều yêu cầu MoMo thu ngay; nếu vẫn gặp mã này thì xử lý trong trang của MoMo rồi bấm "Đồng bộ với cổng".

## Nối ZaloPay

1. Lấy **App ID**, **Key 1** và **Key 2** trong trang ZaloPay dành cho merchant.
2. Trong app: **Kênh thanh toán** → chọn ZaloPay → nhập ba giá trị trên và địa chỉ API (có ghi sẵn dưới ô nhập).
3. Không cần khai báo callback: app gửi URL nhận kết quả kèm mỗi giao dịch. `PUBLIC_URL` phải là HTTPS truy cập được từ Internet.
4. Nạp thử một khoản rồi kiểm tra số dư. Thẻ thử có ở `https://docs.zalopay.vn/docs/developer-tools/test-instructions/testing`.

- Địa chỉ thử chỉ dùng được khi **không** đặt `APP_ENV=production`. Hãy thử trên một bản cài riêng.
- ZaloPay chỉ báo khi thanh toán thành công. Khách bỏ dở thì giao dịch tự hết hạn.
- Đơn ZaloPay có hạn tối thiểu 5 phút, kể cả khi giao dịch trong app đặt hạn ngắn hơn. Tiền trả trong lúc đó vẫn được cộng.

## Nối Stripe

1. Trong trang Stripe, tạo **secret key** (`sk_…`). An toàn hơn là khoá giới hạn (`rk_…`) chỉ có quyền ghi Checkout Sessions. Nếu dùng lưu thẻ và tự nạp thì thêm quyền ghi Customers, PaymentIntents, PaymentMethods và đọc SetupIntents.
2. Trong app: **Kênh thanh toán** → chọn Stripe, chọn tiền tệ (VND hoặc USD), nhập khoá, để trống **Webhook signing secret** rồi lưu. Kênh sẽ hiện **URL webhook**.
3. Trong Stripe Workbench → **Webhooks**, thêm URL đó với bốn sự kiện: `checkout.session.completed`, `checkout.session.expired`, `checkout.session.async_payment_succeeded`, `checkout.session.async_payment_failed`.
4. Chép khoá `whsec_…` Stripe vừa cấp vào kênh. Trước bước này kênh từ chối mọi topup.
5. Với khoá thử, trả bằng thẻ `4242 4242 4242 4242`, ngày hết hạn trong tương lai và CVC bất kỳ, rồi kiểm tra số dư.

- Khoá thử chỉ dùng được khi **không** đặt `APP_ENV=production`. Hãy thử trên một bản cài riêng.
- Số tiền của kênh USD tính bằng cent: `1000` là 10 USD. Stripe đòi tối thiểu tương đương khoảng 0,50 USD.
- Trang thanh toán Stripe có hạn tối thiểu 30 phút, dài hơn hạn 15 phút của giao dịch trong app. Tiền trả sau khi giao dịch hết hạn vẫn được cộng.
- Hoàn tiền và khiếu nại (chargeback) làm trong Stripe **không** tự trừ số dư. Nếu đã hoàn tiền cho một giao dịch chưa được cộng thì đừng bấm đồng bộ, vì Stripe vẫn báo phiên đó là đã trả.

## Lưu thẻ, nạp định kỳ và nạp theo ngưỡng

Hiện chỉ kênh **Stripe** (và cổng giả lập) hỗ trợ. Số thẻ do Stripe giữ; app chỉ lưu mã tham chiếu, 4 số cuối và ngày hết hạn.

```sh
H="Authorization: Bearer $API_KEY"; A=localhost:8080/api/v1
# 1. Lấy setup_url rồi chuyển khách tới đó nhập thẻ. Không trừ tiền.
curl $A/cards -H "$H" -d '{"account_ref":"user-42","channel":"stripe-main","return_url":"https://shop.example/the"}'
# 2a. Nạp 200.000 khi số dư xuống dưới 50.000, tối đa 3 lần trong 24 giờ
curl $A/autopays -H "$H" -d '{"request_id":"auto-1","account_ref":"user-42","card_id":"card_…","type":"threshold","threshold":50000,"amount":200000,"max_per_day":3}'
# 2b. Hoặc nạp 100.000 mỗi tháng (every: day, week, month)
curl $A/autopays -H "$H" -d '{"request_id":"auto-2","account_ref":"user-42","card_id":"card_…","type":"schedule","every":"month","amount":100000,"start_at":"2027-01-01T09:00:00+07:00"}'
# 3. Trừ số dư khi khách tiêu tiền
curl $A/wallets/user-42/debits -H "$H" -d '{"request_id":"mua-1","amount":30000,"currency":"VND"}'
# 4. Hoàn lại một phần hoặc toàn bộ lần trừ đó
curl $A/wallets/user-42/refunds -H "$H" -d '{"request_id":"hoan-1","debit_request_id":"mua-1","amount":10000}'
```

- Hoàn lại được nhiều lần cho tới hết số đã trừ; `refunded_amount` trong phản hồi là tổng đã hoàn. Tiền chỉ cộng lại vào số dư, không trả về thẻ của khách.
- Mọi lần nạp, trừ và hoàn xem và xuất CSV được ở trang **Lịch sử số dư**. Người có quyền Quản trị hoàn được ngay trên trang này, phải ghi lý do; app gửi `debit.refunded` về hệ thống của bạn.
- Có thể trừ thẻ đã lưu ngay lập tức bằng cách thêm `card_id` vào `POST /topups`; kết quả nằm ở `status` của phản hồi.
- `GET /cards?account_ref=`, `DELETE /cards/{id}` (huỷ luôn các lịch dùng thẻ đó), `GET /autopays?account_ref=`, `POST /autopays/{id}/pause`, `/resume`, `/cancel`. Muốn đổi số tiền hay ngưỡng thì huỷ rồi tạo lại.
- Mọi thao tác trên lịch cũng làm được ở trang **Tự động nạp**; tạo, dừng, huỷ và gỡ thẻ cần quyền Quản trị.
- Trừ thẻ lỗi thì thử lại sau 24 giờ. Lỗi 3 lần liên tiếp, thẻ hết hạn hoặc ngân hàng đòi xác thực thì lịch tạm dừng và gửi `autopay.paused`. Khi đó hãy mời khách lưu lại thẻ và tạo lịch mới.
- **Bạn phải có sự đồng ý của khách** trước khi trừ thẻ tự động: nêu rõ số tiền, khi nào trừ và cách huỷ, và giữ lại bằng chứng. Stripe yêu cầu điều này.
- Thẻ thử của Stripe: `4242 4242 4242 4242` trừ được; `4000 0027 6000 3184` luôn đòi xác thực nên lịch sẽ tạm dừng; `4000 0000 0000 0341` lưu được nhưng trừ thì bị từ chối.

## Webhook về hệ thống của merchant

Đặt URL ở tab **Webhook**. Khoá ký hiện ra một lần. Dịch vụ gửi `POST` JSON khi giao dịch có kết quả:

```json
{"event_id":"evt_…","type":"topup.paid","created_at":"…","data":{"ref":"…","request_id":"order-1","account_ref":"user-42","status":"paid","amount":100000,"paid_amount":100000,"currency":"VND"}}
```

`data` có cùng dạng với `GET /api/v1/topups/{ref}`, trừ link và mã QR thanh toán. Loại sự kiện: `topup.paid`, `topup.failed`, `topup.expired`, `card.saved` khi khách lưu thẻ xong, `autopay.paused` khi lịch tự nạp bị dừng vì lỗi, `debit.refunded` khi một lần trừ được hoàn từ trang quản trị (ba loại này có `data` như API tương ứng), và `ping` khi gửi thử. Hoàn qua API thì không gửi `debit.refunded`. Khách trả lệch tiền thì chỉ báo sau khi có người duyệt; hãy dùng `paid_amount` chứ không phải `amount`.

Phía nhận cần:

1. Kiểm tra `X-Signature` trên **nguyên văn** nội dung nhận được, trước khi đọc JSON.
2. Bỏ qua `event_id` đã xử lý, vì một tin có thể tới nhiều lần.
3. Không dựa vào thứ tự tin. `topup.paid` có thể tới sau `topup.expired` hoặc `topup.failed` nếu tiền về muộn; khi đó `paid` là kết quả đúng.
4. Trả HTTP 2xx trong 10 giây. Trường hợp khác (kể cả redirect) tính là lỗi và được gửi lại, tối đa 10 lần trong khoảng 11 giờ. Sau đó tin nằm ở mục "không gửi được" để gửi lại bằng tay.

```python
import hashlib, hmac, time

def verify(key: str, header: str, body: bytes) -> bool:
    t, v1 = (p.split("=", 1)[1] for p in header.split(","))
    want = hmac.new(key.encode(), t.encode() + b"." + body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(want, v1) and abs(time.time() - int(t)) < 300
```

## Đối soát

- **Qua API**: hỏi cổng từng giao dịch trong kỳ. Lượt hằng ngày chạy cho **ngày hôm qua**; nếu máy chủ dừng nhiều ngày, các ngày cũ hơn phải chạy tay.
- **Qua file**: tải CSV (UTF-8, tối đa 10 MB), kiểm tra cột được đoán sẵn và giá trị trạng thái nghĩa là thành công, rồi chạy. Kỳ được chọn phải đúng với kỳ của file.
- Đối soát chỉ báo chênh lệch, không tự sửa số dư. File gốc được lưu cùng lượt đối soát.

## Kiểm thử

```sh
TEST_DATABASE_URL='postgres://postgres@localhost:5432/postgres' go test -race ./...
```

Test tạo và xoá database riêng (`pgw_test_*`). Không đặt biến này thì test tích hợp bị bỏ qua.
