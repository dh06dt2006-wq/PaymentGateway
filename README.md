# PaymentGateway

Cầu nối giữa ứng dụng của bạn và nhiều cổng thanh toán: một API, một trang thanh toán, một loại webhook. Key cổng đứng tên bạn và tiền về thẳng tài khoản của bạn; dịch vụ không nhận hay giữ tiền.

Tài liệu: [Cài bản private](deploy/private/README.md) · [Nối ứng dụng của bạn](docs/INTEGRATION.md) · [Plugin WooCommerce](plugins/woocommerce/README.md) · [SDK PHP](sdk/php/README.md) · [OpenAPI](docs/api/openapi.json) · [Kế hoạch plugin](docs/PLUGIN_PLAN.md) · [Đặc tả](docs/SPEC.md) · [Thiết kế kỹ thuật](docs/TECHNICAL_DESIGN.md)

## Tiến độ

- [x] **M1 Lõi**: nhiều merchant, mã hoá key, quyết toán, sổ cái, bộ quét, API, cổng giả lập
- [x] **M2 Cổng**: payOS (đã đối chiếu tài liệu và SDK chính thức, chưa thử với tài khoản thật), VNPAY (đã đối chiếu tài liệu chính thức, chưa thử với sandbox), MoMo (đối chiếu một phần, chưa thử với MoMo), ZaloPay (đã đối chiếu tài liệu chính thức, chưa tạo được đơn thử thật), Stripe (đã đối chiếu tài liệu và SDK chính thức, chưa thử với tài khoản thật)
- [x] **M3 Quản trị**: phân quyền, cấu hình kênh, lịch sử giao dịch, duyệt lệch tiền, nhật ký
- [x] **M4 Đối soát**: qua API (thủ công và hằng ngày) và file CSV
- [x] **M6 Tự động nạp**: lưu thẻ, nạp định kỳ, nạp khi số dư dưới ngưỡng, trừ số dư (hiện chỉ có Stripe, chưa thử với tài khoản thật)
- [x] **P1 Cầu nối**: thanh toán không qua ví, trang chọn cổng, quy đổi credit, key có quyền và chữ ký, xác thực hai bước, OpenAPI, bộ kiểm thử chung
- [x] **Mở rộng**: chạy nhiều bản, tách vai trò; giao diện riêng của ứng dụng, link thanh toán, nhúng iframe
- [x] **P2 Bản private**: gói cài Docker có HTTPS, trang thiết lập lần đầu, tự kiểm tra, sao lưu mã hoá, khôi phục, nâng cấp tự quay lui, quy trình phát hành có chữ ký (chưa phát hành bản nào)
- [x] **P3 SDK và plugin đầu tiên**: SDK PHP, plugin WooCommerce; mua trọn vẹn một đơn trên WordPress thật qua cổng giả lập, trên bản cũ nhất và mới nhất được hỗ trợ (chưa phát hành)
- [ ] **M5 Sẵn sàng chạy**: ~~webhook gửi đi~~, ~~Docker~~, thử với tài khoản thật của từng cổng

**Chưa có cổng nào được kiểm chứng với tiền thật.** Hãy thử một khoản nhỏ trước khi dùng.

## Chạy thử

Mục này dành cho người phát triển. Để cài lên máy chủ thật, dùng [gói private](deploy/private/README.md).

Schema tự tạo khi khởi động.

### Bằng Docker

```sh
cp .env.example .env          # rồi điền POSTGRES_PASSWORD và MASTER_KEYS theo hướng dẫn trong file
docker compose up -d --build --wait
docker compose exec app /server create-admin -email ban@example.com   # in mật khẩu một lần
```

Lần đăng nhập đầu phải thiết lập ứng dụng xác thực (Google Authenticator, 1Password…).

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
bin/server create-api-key  -merchant shop-a -name thu -bearer      # in ra API key
echo '{"secret":"doi-khoa-nay"}' | bin/server create-channel \
  -merchant shop-a -code mock-main -provider mock -min 1000 -max 50000000
```

`-bearer` cho phép gửi thẳng key, tiện thử bằng curl. Khi chạy thật hãy bỏ nó: key mặc định phải [ký từng yêu cầu](docs/INTEGRATION.md#4-ký-yêu-cầu).

```sh
curl localhost:8080/api/v1/payments -H "Authorization: Bearer $API_KEY" -d '{
  "request_id":"order-1", "amount":100000, "currency":"VND", "description":"Đơn hàng 1"}'
```

Mở `checkout_url` để chọn cổng và giả lập thanh toán, rồi xem tab **Thanh toán**.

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
| `TRUSTED_PROXIES` | | Dải IP của reverse proxy, ví dụ `10.0.0.0/8`. **Cần đặt khi chạy sau proxy**, nếu không mọi khách trông như cùng một IP |
| `SMTP_URL`, `MAIL_FROM` | | `smtps://user:pass@host:465` để gửi email báo thay đổi nhạy cảm. Bỏ trống là không gửi |
| `ROLE` | | `all` (mặc định), `public`, `admin` hoặc `worker`, xem [Chạy nhiều bản](#chạy-nhiều-bản) |
| `REPLICAS` | | Số bản nhận khách, mặc định 1. Mỗi bản cho qua một phần tương ứng của giới hạn tốc độ |
| `RATE_PER_IP`, `RATE_PER_KEY`, `RATE_PER_MERCHANT` | | Số yêu cầu mỗi giây của cả hệ thống, mặc định 30, 20, 50 |
| `ENABLE_MOCK` | | `true` để bật cổng giả lập, chỉ dùng được khi chạy một bản |

`DATABASE_URL`, `MASTER_KEYS` và `SMTP_URL` đọc được từ file: đặt `MASTER_KEYS_FILE=/đường/dẫn` thay cho `MASTER_KEYS`.

**Tự kiểm tra**: `bin/server check` soi cấu hình, database, khoá chính, đường ra các cổng và lịch sao lưu mà không sửa gì; mã thoát khác 0 khi có mục hỏng. Trang **Hệ thống** hiện cùng kết quả.

**Đổi khoá chính**: đặt `MASTER_KEYS="k2:<mới>,k1:<cũ>"` cho **mọi** bản đang chạy, khởi động lại, chạy `bin/server rotate-keys`, sau đó mới bỏ `k1`.

## Chạy nhiều bản

Một bản với `ROLE=all` là đủ để bắt đầu. Khi cần chịu tải hoặc không muốn ngừng lúc một máy hỏng, chạy cùng image với vai trò khác nhau, chung database và chung `MASTER_KEYS`:

| `ROLE` | Làm gì | Số bản | Mở ra ngoài |
|---|---|---|---|
| `public` | API, trang khách trả tiền, webhook từ cổng | Hai trở lên, sau bộ cân bằng tải | `/api`, `/pay`, `/l`, `/webhooks`, `/return` |
| `admin` | Trang quản trị | Một là đủ | `/admin`, nên chỉ cho mạng nội bộ hoặc VPN |
| `worker` | Hỏi lại cổng, gửi webhook, trừ thẻ theo lịch, đối soát hằng ngày, gửi email | Một hoặc hai | Không |

- Không cần phiên dính: khách và quản trị viên có thể rơi vào bản nào cũng được.
- Bộ cân bằng tải hỏi `/readyz` (mất database thì trả 503). `/healthz` chỉ báo tiến trình còn sống.
- Đặt `REPLICAS` bằng số bản `public`. Thêm hay bớt bản thì sửa số này rồi khởi động lại, nếu không giới hạn tốc độ sẽ lỏng hoặc chặt hơn mong muốn.
- Mọi bản dùng cùng một `PUBLIC_URL`; reverse proxy chuyển `/admin` tới bản `admin`, còn lại tới các bản `public`.
- Bản cũ từ chối khởi động trên database đã được bản mới nâng cấp. Bản cũ đang chạy thì vẫn chạy tiếp trong lúc bạn thay dần.
- Mỗi bản mở nhiều kết nối database. Thêm `?pool_max_conns=10` vào `DATABASE_URL` để tổng số không vượt `max_connections` của PostgreSQL.
- Database vẫn là một điểm chung: muốn chịu được lỗi máy thì cần PostgreSQL có bản dự phòng.

Đo trên một máy 4 nhân chạy chung cả PostgreSQL và công cụ đo: khoảng 2.400 đến 3.000 lần tạo thanh toán mỗi giây. Đây chưa tính thời gian cổng thật trả lời. Hai bản `worker` cùng chạy gửi 6.000 webhook, không thanh toán nào bị báo trùng.

## Quyền

| Vai trò | Được làm |
|---|---|
| Quản trị nền tảng | Tạo, khoá merchant và tài khoản; toàn quyền mọi merchant |
| Quản trị | Cấu hình kênh, API key, webhook, thành viên, duyệt lệch tiền, hoàn lần trừ số dư, xem nhật ký |
| Vận hành | Xem giao dịch, đồng bộ với cổng, chạy và xử lý đối soát, gửi lại webhook |
| Người xem | Xem và xuất giao dịch, xem và xuất lịch sử số dư, xem kết quả đối soát |

### Đăng nhập và thao tác nhạy cảm

- Mọi tài khoản phải bật xác thực hai bước. Mất điện thoại thì dùng mã dự phòng, nhờ quản trị nền tảng gỡ, hoặc chạy `bin/server reset-2fa -email …`.
- Sửa key cổng, tạo API key, đổi webhook, tên miền, thành viên, duyệt lệch tiền và hoàn tiền phải nhập lại mã nếu lần nhập trước đã quá 10 phút (30 phút với form đang điền dở).
- Có `SMTP_URL` thì người có vai trò Quản trị của merchant nhận email khi các mục trên thay đổi; chủ tài khoản nhận email khi mật khẩu hoặc xác thực hai bước thay đổi.
- Sai mật khẩu hoặc sai mã 10 lần trong 15 phút thì bị chặn. Giới hạn này đếm chung cho mọi bản đang chạy.

## API key

| Quyền | Được làm |
|---|---|
| `checkout:create`, `payment:read` | Mặc định, dùng cho plugin: tạo và xem thanh toán, tính credit |
| `card:charge` | Lưu thẻ, trừ thẻ, đặt lịch. Bắt buộc có hạn mức mỗi ngày; một lịch chỉ tính vào hạn mức của ngày đặt lịch. Đừng đặt trong plugin |
| `wallet` | Chỉ khi bật chế độ giữ số dư |

Key tạo trước bản này vẫn dùng được với đủ quyền như cũ. Hãy tạo key mới đúng quyền rồi thu hồi key cũ.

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

## Lưu thẻ và trừ thẻ định kỳ

Hiện chỉ kênh **Stripe** (và cổng giả lập) hỗ trợ. Số thẻ do Stripe giữ; app chỉ lưu mã tham chiếu, 4 số cuối và ngày hết hạn. Key phải có quyền `card:charge`:

```sh
bin/server create-api-key -merchant shop-a -name may-chu -bearer \
  -scopes checkout:create,payment:read,card:charge -daily-limit VND=10000000

H="Authorization: Bearer $API_KEY"; A=localhost:8080/api/v1
# 1. Lấy setup_url rồi chuyển khách tới đó nhập thẻ. Không trừ tiền.
curl $A/cards -H "$H" -d '{"account_ref":"user-42","channel":"stripe-main"}'
# 2a. Trừ thẻ ngay, ví dụ khi khách sắp hết credit
curl $A/payments -H "$H" -d '{"request_id":"nap-1","amount":200000,"currency":"VND","account_ref":"user-42","card_id":"card_…"}'
# 2b. Hoặc trừ 100.000 mỗi tháng (every: day, week, month)
curl $A/autopays -H "$H" -d '{"request_id":"auto-1","account_ref":"user-42","card_id":"card_…","type":"schedule","every":"month","amount":100000}'
```

- Mỗi kỳ sinh một thanh toán và gửi `payment.paid` hoặc `payment.failed`.
- Dừng, chạy lại, huỷ lịch và gỡ thẻ làm được qua API hoặc ở tab **Thẻ và định kỳ**. Muốn đổi số tiền thì huỷ rồi tạo lại.
- Trừ thẻ lỗi thì thử lại sau 24 giờ. Lỗi 3 lần liên tiếp, thẻ hết hạn hoặc ngân hàng đòi xác thực thì lịch tạm dừng và gửi `autopay.paused`. Khi đó hãy mời khách lưu lại thẻ và tạo lịch mới.
- **Bạn phải có sự đồng ý của khách** trước khi trừ thẻ tự động: nêu rõ số tiền, khi nào trừ và cách huỷ, và giữ lại bằng chứng. Stripe yêu cầu điều này.
- Thẻ thử của Stripe: `4242 4242 4242 4242` trừ được; `4000 0027 6000 3184` luôn đòi xác thực nên lịch sẽ tạm dừng; `4000 0000 0000 0341` lưu được nhưng trừ thì bị từ chối.

## Webhook về hệ thống của bạn

Đặt URL ở tab **Webhook**; khoá ký hiện ra một lần. Cách kiểm tra chữ ký và các điều phải làm khi nhận tin nằm ở [docs/INTEGRATION.md](docs/INTEGRATION.md#4-nhận-webhook), code mẫu ở [examples/python/paymentgateway.py](examples/python/paymentgateway.py).

- Tin lỗi được gửi lại tối đa 10 lần trong khoảng 11 giờ, sau đó nằm ở mục "không gửi được" để gửi lại bằng tay.
- Bấm **Đổi khoá ký** thì trong 48 giờ mỗi tin được ký bằng cả hai khoá. Nếu khoá cũ đã lộ, bấm **Ngừng khoá cũ ngay**.

## Chế độ giữ số dư (tắt mặc định)

Bản đầu của dịch vụ có ví: nạp số dư, trừ, hoàn, sổ cái và tự nạp theo ngưỡng (`/topups`, `/wallets`). Chế độ này tắt với merchant mới, và vẫn bật với merchant đã có giao dịch trước khi nâng cấp. Quản trị nền tảng bật tắt ở tab **Tích hợp**. Các API này không nằm trong OpenAPI và không nên dùng cho plugin mới.

## Đối soát

- **Qua API**: hỏi cổng từng giao dịch trong kỳ. Lượt hằng ngày chạy cho **ngày hôm qua**; nếu máy chủ dừng nhiều ngày, các ngày cũ hơn phải chạy tay.
- **Qua file**: tải CSV (UTF-8, tối đa 10 MB), kiểm tra cột được đoán sẵn và giá trị trạng thái nghĩa là thành công, rồi chạy. Kỳ được chọn phải đúng với kỳ của file.
- Đối soát chỉ báo chênh lệch, không tự sửa số dư. File gốc được lưu cùng lượt đối soát.

## Kiểm thử

```sh
TEST_DATABASE_URL='postgres://postgres@localhost:5432/postgres' go test -race ./...
```

Bộ kiểm thử cho plugin viết bằng ngôn ngữ khác: xem [docs/INTEGRATION.md](docs/INTEGRATION.md#6-bộ-kiểm-thử-chung).

Test tạo và xoá database riêng (`pgw_test_*`). Không đặt biến này thì test tích hợp bị bỏ qua.

Thử gói private từ đầu tới cuối (cài, sao lưu, khôi phục, nâng cấp), cần Docker:

```sh
docker build --build-arg VERSION=a -t pgw:a . && docker build --build-arg VERSION=b -t pgw:b .
scripts/smoke-private.sh pgw:a pgw:b
```

## Phát hành

Đẩy tag dạng `v1.2.3`. GitHub Actions chạy lại mọi kiểm tra, build image cho amd64 và arm64, ký image và gói cài bằng cosign, kèm SBOM, rồi tạo **bản nháp** phát hành để bạn xem trước khi công bố. Lần đầu, vào trang package trên GitHub đổi image sang công khai để người khác tải được.
