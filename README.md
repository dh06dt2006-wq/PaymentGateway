# PaymentGateway

Cầu nối giữa ứng dụng của bạn và nhiều cổng thanh toán: một API, một trang thanh toán, một loại webhook. Key cổng đứng tên bạn và tiền về thẳng tài khoản của bạn; dịch vụ không nhận hay giữ tiền.

Tài liệu: [Cài bản private](deploy/private/README.md) · [Nối ứng dụng của bạn](docs/INTEGRATION.md) · Plugin [WooCommerce](plugins/woocommerce/README.md), [WHMCS](plugins/whmcs/README.md) · SDK [PHP](sdk/php/README.md), [Node](sdk/node/README.md), [Python](sdk/python/README.md) · [OpenAPI](docs/api/openapi.json) · [Kế hoạch plugin](docs/PLUGIN_PLAN.md) · [Đặc tả](docs/SPEC.md) · [Thiết kế kỹ thuật](docs/TECHNICAL_DESIGN.md)

## Tiến độ

- [x] **M1 Lõi**: nhiều merchant, mã hoá key, quyết toán, bộ quét, API, cổng giả lập
- [x] **M2 Cổng**: payOS (đã đối chiếu tài liệu và SDK chính thức, chưa thử với tài khoản thật), VNPAY (đã đối chiếu tài liệu chính thức, chưa thử với sandbox), MoMo (đối chiếu một phần, chưa thử với MoMo), ZaloPay (đã đối chiếu tài liệu chính thức, chưa tạo được đơn thử thật), SePay (đã đối chiếu tài liệu chính thức và trang thử công khai của SePay, chưa thử với tài khoản riêng), PayPal (đã đối chiếu tài liệu chính thức, chưa thử với tài khoản Sandbox), Stripe (đã đối chiếu tài liệu và SDK chính thức, chưa thử với tài khoản thật)
- [x] **M3 Quản trị**: phân quyền, cấu hình kênh, lịch sử giao dịch, duyệt lệch tiền, nhật ký
- [x] **M4 Đối soát**: qua API (thủ công và hằng ngày) và file CSV
- [x] **M6 Thẻ và định kỳ**: lưu thẻ, trừ thẻ theo lịch (Stripe, ví MoMo và ví ZaloPay, chưa thử với tài khoản thật)
- [x] **P1 Cầu nối**: thanh toán không qua ví, trang chọn cổng, quy đổi credit, key có quyền và chữ ký, xác thực hai bước, OpenAPI, bộ kiểm thử chung
- [x] **Mở rộng**: chạy nhiều bản, tách vai trò; giao diện riêng của ứng dụng, link thanh toán, nhúng iframe, cửa sổ bật lên
- [x] **P2 Bản private**: gói cài Docker có HTTPS, trang thiết lập lần đầu, tự kiểm tra, sao lưu mã hoá, khôi phục, nâng cấp tự quay lui, quy trình phát hành có chữ ký (chưa phát hành bản nào)
- [x] **P3 SDK và plugin đầu tiên**: SDK PHP, plugin WooCommerce; mua trọn vẹn một đơn trên WordPress thật qua cổng giả lập, trên bản cũ nhất và mới nhất được hỗ trợ (chưa phát hành)
- [x] **P5 Hoàn thiện**: khiếu nại thẻ, hoàn tiền làm ngoài app, báo cáo, dữ liệu của người trả tiền, nhật ký mở khoá
- [x] **P6 Nhiều ứng dụng nối được hơn**: SDK Node và Python, cửa sổ bật lên, module WHMCS (mới chạy trên WHMCS giả)
- [x] **P4 Bản trung tâm**, phần mềm: nút Kết nối, khoá riêng cho từng merchant, tách tiến trình, lớp ngăn cách trong database, người vận hành không vào được merchant, hoàn tiền qua cổng, giám sát và trang trạng thái
- [ ] **P4 Bản trung tâm**, việc cần người ngoài: kiểm thử xâm nhập, ý kiến pháp lý, chạy thử với vài bên quen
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
| `MASTER_KEYS` | ✓ | `id:base64(32 byte)`, cách nhau bằng dấu phẩy; khoá đầu dùng để mã hoá. Không đặt cho `ROLE=admin`. Bỏ được nếu dùng `KMS_URL` |
| `MASTER_PUBLIC_KEY`, `ADMIN_KEYS` | `ROLE=admin` | Xem [Chạy nhiều bản](#chạy-nhiều-bản) |
| `KMS_URL`, `KMS_TOKEN` | | Giữ khoá chính trong HashiCorp Vault hoặc OpenBao thay cho `MASTER_KEYS`: `https://vault.example/v1/transit/keys/<tên>`, loại khoá `aes256-gcm96`. Dùng `KMS_TOKEN_FILE` thì file được đọc lại mỗi lần gọi |
| `PUBLIC_URL` | ✓ | URL công khai để cổng gọi webhook |
| `ADMIN_URL` | | Tên miền riêng cho trang quản trị, ví dụ `https://admin.example.com`. Mặc định trùng `PUBLIC_URL` |
| `LISTEN_ADDR` | | Mặc định `:8080` |
| `APP_ENV` | | `production` bắt buộc HTTPS, cấm cổng giả lập và cấm địa chỉ thử của VNPAY, MoMo, ZaloPay, SePay, PayPal và khoá thử của Stripe |
| `RECON_DAILY_AT` | | Giờ đối soát hằng ngày theo giờ Việt Nam, mặc định `01:00`; `off` để tắt |
| `WEBHOOK_ALLOW_PRIVATE` | | `true` cho phép webhook gửi tới `http` và mạng nội bộ. Chỉ bật khi tin cậy mọi quản trị merchant |
| `TRUSTED_PROXIES` | | Dải IP của reverse proxy, ví dụ `10.0.0.0/8`. **Cần đặt khi chạy sau proxy**, nếu không mọi khách trông như cùng một IP |
| `SMTP_URL`, `MAIL_FROM` | | `smtps://user:pass@host:465` để gửi email báo thay đổi nhạy cảm và sự cố. Bỏ trống là không gửi |
| `SIGNUP_TERMS_URL` | | Địa chỉ https của bản điều khoản. Đặt thì **người lạ tự mở được cửa hàng**, xem [Cho người lạ tự đăng ký](#cho-người-lạ-tự-đăng-ký). Cần `SMTP_URL` |
| `SIGNUP_DAILY_MAX` | | Số cửa hàng mới nhận mỗi ngày, mặc định 20 |
| `BILLING_MERCHANT` | | Mã merchant nhận phí dùng app, xem [Bán gói dịch vụ](#bán-gói-dịch-vụ). Bỏ trống là không thu phí |
| `METRICS_TOKEN` | | Ít nhất 16 ký tự; đặt thì mở `/metrics`, xem [Giám sát](#giám-sát) |
| `ROLE` | | `all` (mặc định), `public`, `admin` hoặc `worker`, xem [Chạy nhiều bản](#chạy-nhiều-bản) |
| `REPLICAS` | | Số bản nhận khách, mặc định 1. Mỗi bản cho qua một phần tương ứng của giới hạn tốc độ |
| `RATE_PER_IP`, `RATE_PER_KEY`, `RATE_PER_MERCHANT` | | Số yêu cầu mỗi giây của cả hệ thống, mặc định 30, 20, 50 |
| `ENABLE_MOCK` | | `true` để bật cổng giả lập, chỉ dùng được khi chạy một bản |

Tài khoản trong `DATABASE_URL` phải sở hữu database nhưng **không được là superuser**, nếu không lớp ngăn cách merchant trong database mất tác dụng. Không dùng được PgBouncer ở chế độ transaction.

`DATABASE_URL`, `MASTER_KEYS`, `ADMIN_KEYS`, `KMS_TOKEN`, `SMTP_URL` và `METRICS_TOKEN` đọc được từ file: đặt `MASTER_KEYS_FILE=/đường/dẫn` thay cho `MASTER_KEYS`.

**Tự kiểm tra**: `bin/server check` soi cấu hình, database, khoá chính, đường ra các cổng và lịch sao lưu mà không sửa gì; mã thoát khác 0 khi có mục hỏng. Trang **Hệ thống** hiện cùng kết quả.

**Đổi khoá chính**: đặt `MASTER_KEYS="k2:<mới>,k1:<cũ>"` cho **mọi** bản đang chạy, khởi động lại, chạy `bin/server rotate-keys`, sau đó mới bỏ `k1`. Có tiến trình `admin` thì cập nhật cả `MASTER_PUBLIC_KEY`. Chuyển sang KMS cũng vậy: đặt `KMS_URL` cạnh `MASTER_KEYS`, chạy `rotate-keys`, rồi bỏ `MASTER_KEYS`.

**Nghi lộ key của một merchant**: `bin/server replace-key -merchant shop-a` đổi khoá riêng của merchant đó. Sau đó vẫn phải đổi key ở phía cổng, vì key cũ có thể đã bị đọc.

## Chạy nhiều bản

Một bản với `ROLE=all` là đủ để bắt đầu. Khi cần chịu tải hoặc không muốn ngừng lúc một máy hỏng, chạy cùng image với vai trò khác nhau, chung database:

| `ROLE` | Làm gì | Khoá được giao | Số bản | Mở ra ngoài |
|---|---|---|---|---|
| `public` | API, trang khách trả tiền, webhook từ cổng, trang trạng thái | `MASTER_KEYS` | Hai trở lên, sau bộ cân bằng tải | `/api`, `/connect`, `/pay`, `/l`, `/webhooks`, `/return`, `/status` |
| `admin` | Trang quản trị | `MASTER_PUBLIC_KEY` và `ADMIN_KEYS` | Một là đủ | `/admin`, nên ở tên miền riêng (`ADMIN_URL`) |
| `worker` | Hỏi lại cổng, gửi webhook, trừ thẻ theo lịch, hoàn tiền, đối soát hằng ngày, gửi email, giám sát | `MASTER_KEYS` | Một hoặc hai | Không |

Tiến trình `admin` nhập được key cổng nhưng **không đọc lại được**, nên chiếm được trang quản trị chưa phải là lấy được key của mọi merchant. Cấp khoá cho nó:

```sh
bin/server public-key                                    # chạy ở nơi có MASTER_KEYS, in MASTER_PUBLIC_KEY
export ADMIN_KEYS="a1:$(openssl rand -base64 32)"        # khoá riêng cho xác thực hai bước, id khác các id trong MASTER_KEYS
```

Đang chạy một tiến trình với tài khoản đã có thì đặt `ADMIN_KEYS` cạnh `MASTER_KEYS`, chạy `rotate-keys`, rồi mới tách. Nút cần gọi cổng (đồng bộ, đối soát) khi đó do `worker` làm hộ, kết quả hiện sau vài giây.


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
| Quản trị nền tảng | Tạo, khoá merchant và tài khoản, trang Hệ thống. **Không vào được merchant** nếu không phải thành viên, trừ khi được cho vào hỗ trợ |
| Quản trị | Cấu hình kênh, API key, webhook, thành viên, duyệt lệch tiền, hoàn tiền, xem nhật ký, xem ai mở khoá cổng, dữ liệu khách |
| Vận hành | Xem giao dịch, đồng bộ với cổng, chạy và xử lý đối soát, gửi lại webhook |
| Người xem | Xem và xuất giao dịch, xem kết quả đối soát |

Cần người vận hành giúp thì quản trị của merchant mở quyền hỗ trợ ở tab **Thành viên**: chỉ xem hoặc vận hành, tối đa 7 ngày, gỡ được bất cứ lúc nào, và mỗi trang họ mở đều vào nhật ký của merchant. Quyền này không chạm được tới key cổng, API key, webhook hay thành viên.

Merchant mất hết tài khoản quản trị: người có quyền trên máy chủ chạy `bin/server add-member -merchant shop-a -email …`.

### Đăng nhập và thao tác nhạy cảm

- Mọi tài khoản phải bật xác thực hai bước. Mất điện thoại thì dùng mã dự phòng, nhờ quản trị nền tảng gỡ, hoặc chạy `bin/server reset-2fa -email …`.
- Quên mật khẩu: bấm **Quên mật khẩu** ở trang đăng nhập để nhận link đặt lại (cần `SMTP_URL`). Vẫn cần mã hai bước hoặc passkey để vào.
- Nên thêm **passkey** (bấm vào email của bạn ở góc phải): đăng nhập bằng vân tay, khuôn mặt hoặc mã mở khoá máy. Trang giả lấy được mật khẩu và mã 6 số nhưng không lấy được passkey, nên tài khoản có passkey thì mã 6 số không đăng nhập được nữa. Mất thiết bị thì dùng mã dự phòng. Cần `ADMIN_URL` là https với tên miền; đổi tên miền thì phải thêm lại passkey.
- Sửa key cổng, tạo API key, đổi webhook, tên miền, thành viên, duyệt lệch tiền và hoàn tiền phải nhập lại mã nếu lần nhập trước đã quá 10 phút (30 phút với form đang điền dở).
- Có `SMTP_URL` thì người có vai trò Quản trị của merchant nhận email khi các mục trên thay đổi; chủ tài khoản nhận email khi mật khẩu, passkey hoặc xác thực hai bước thay đổi.
- Sai mật khẩu hoặc sai mã 10 lần trong 15 phút thì bị chặn. Giới hạn này đếm chung cho mọi bản đang chạy.

### Cho người lạ tự đăng ký

Mặc định tắt: chỉ người vận hành tạo được merchant. Đặt `SIGNUP_TERMS_URL` (và `SMTP_URL`) thì trang đăng nhập có thêm nút **Mở cửa hàng**. Chỉ bật khi đã có ý kiến pháp lý và kết quả kiểm thử xâm nhập, vì từ đó ai cũng vào được.

- Người đăng ký nhập email, tên cửa hàng, website và đồng ý điều khoản; mở link trong email để đặt mật khẩu, rồi bật xác thực hai bước. Đăng nhập xong là thêm kênh và nhận thanh toán được ngay.
- Cửa hàng mới theo gói **Chờ duyệt**: 2.000.000 ₫ (80 USD) mỗi khoản, 10.000.000 ₫ (400 USD) mỗi ngày, 100 khoản mỗi tháng. Trang thanh toán nhắc khách rằng cửa hàng chưa được xác minh, kèm website đã đăng ký và chỗ báo lừa đảo.
- Ba người khác nhau báo trong 30 ngày thì cửa hàng chưa duyệt tự khoá. Người vận hành nhận email cho từng lời báo.
- Chủ cửa hàng xin duyệt ở tab **Gói**. Người vận hành xem ở trang Merchant → **Xem**, mở website kiểm tra rồi bấm **Duyệt cửa hàng**. Duyệt xong thì sang gói Miễn phí: 10.000.000 ₫ (400 USD) mỗi khoản, 50.000.000 ₫ (2.000 USD) mỗi ngày, 300 khoản mỗi tháng.
- Chống mở hàng loạt: một hộp thư mở được một cửa hàng (kể cả viết kiểu `ten+1@`), một người chỉ có một cửa hàng chờ duyệt, cả hệ thống nhận tối đa `SIGNUP_DAILY_MAX` cửa hàng mỗi ngày.

Merchant do người vận hành tạo không có hạn mức.

### Bán gói dịch vụ

Phí dùng app là một khoản thanh toán bình thường vào merchant của chính bạn. App không trừ gì từ tiền khách trả cho các cửa hàng.

1. Tạo một merchant cho mình, thêm kênh thanh toán như mọi merchant khác, rồi đặt `BILLING_MERCHANT=<mã merchant đó>` cho tiến trình `admin` (hoặc `all`).
2. Ở trang **Gói dịch vụ**, tạo các gói: giá mỗi tháng, hạn mức mỗi khoản, mỗi ngày và số khoản mỗi tháng. Sửa hạn mức áp ngay cho cửa hàng đang dùng; sửa giá chỉ áp cho lần mua sau.
3. Cửa hàng đã duyệt mua 1, 3, 6 hoặc 12 tháng ở tab **Gói**. Trả xong là gói có hiệu lực.

- Gia hạn thì nối tiếp hạn cũ. Đổi gói thì phần đã trả mà chưa dùng được quy ra thời gian của gói mới theo giá.
- App gửi email nhắc trước 7 ngày, trước 1 ngày và lúc hết hạn. Hết hạn thì hạn mức còn giữ 7 ngày, sau đó về gói Miễn phí. Hoàn tiền cho khách không bao giờ bị hạn mức chặn.
- App không tự trừ tiền gói định kỳ và không xuất hoá đơn thuế. Hoàn phí cho cửa hàng thì hoàn ở merchant của bạn, rồi **đặt gói bằng tay** ở trang Merchant → **Xem**; app không tự rút ngắn gói. Mục đó cũng dùng để tặng gói hoặc khi thu phí ngoài app.

## API key

| Quyền | Được làm |
|---|---|
| `checkout:create`, `payment:read` | Mặc định, dùng cho plugin: tạo và xem thanh toán, tính credit |
| `payment:refund` | Hoàn tiền cho khách qua cổng đã thu. Bắt buộc có hạn mức mỗi ngày (`-refund-limit VND=…`) |
| `card:charge` | Lưu thẻ, trừ thẻ, đặt lịch. Bắt buộc có hạn mức mỗi ngày; một lịch chỉ tính vào hạn mức của ngày đặt lịch. Đừng đặt trong plugin |

Website kết nối bằng [nút Kết nối](docs/INTEGRATION.md#nút-kết-nối) có key riêng, chỉ thấy đơn của mình, và được quản lý ở tab **Tích hợp**.

Key tạo trước bản này vẫn dùng được với đủ quyền như cũ. Hãy tạo key mới đúng quyền rồi thu hồi key cũ.

## Nối payOS

1. Trong trang quản trị payOS, tạo kênh thanh toán và lấy Client ID, API Key, Checksum Key.
2. Trong app: **Kênh thanh toán** → chọn payOS → nhập ba giá trị trên.
3. Mở lại kênh vừa tạo, chép **URL webhook** và dán vào kênh thanh toán ở trang payOS. payOS gọi thử ngay lúc lưu, nên `PUBLIC_URL` phải là địa chỉ HTTPS truy cập được từ Internet.
4. payOS **không có môi trường thử riêng**, nên hãy trả một khoản tiền thật nhỏ rồi kiểm tra trang **Thanh toán** và tab **Đối soát**.

- Nội dung chuyển khoản là 9 số cuối của mã giao dịch.
- Khách chuyển thiếu thì giao dịch vào "Cần kiểm tra" với **tổng** đã nhận. Nếu khách chuyển bù, tổng được cập nhật; người duyệt nên bấm "Đồng bộ với cổng" trước khi duyệt. Với tài khoản liên kết VietQR Pro, theo payOS, ngân hàng sẽ từ chối hoặc **hoàn tiền** khi khách chuyển sai số, nên phải kiểm tra tiền còn trong tài khoản rồi mới duyệt.
- Mỗi kênh payOS chỉ dùng cho một kênh trong app, vì payOS chỉ gọi về một URL.

## Nối VNPAY

1. Đăng ký tài khoản thử ở `https://pay.vnpaytest.vn/dev-registration`. VNPAY cấp TmnCode và HashSecret.
2. Trong app: **Kênh thanh toán** → chọn VNPAY → nhập hai giá trị trên và hai URL. URL của môi trường thử có ghi sẵn dưới ô nhập; URL của môi trường thật do VNPAY cấp khi nghiệm thu.
3. Mở lại kênh, chép **URL webhook** và khai báo làm **IPN URL** với VNPAY. Địa chỉ này phải là HTTPS truy cập được từ Internet.
4. Trả thử bằng thẻ test của VNPAY rồi kiểm tra trang **Thanh toán**.

- Địa chỉ sandbox chỉ dùng được khi **không** đặt `APP_ENV=production`, để tiền thử không bị cộng như tiền thật. Hãy thử trên một bản cài riêng.
- Mã `07` (ngân hàng đã trừ tiền nhưng VNPAY nghi ngờ gian lận): app không cộng tiền và để giao dịch chờ. Xử lý trong trang quản trị của VNPAY, sau đó mở giao dịch và bấm "Đồng bộ với cổng".
- Khách không mở trang thanh toán thì VNPAY báo không có giao dịch; app để giao dịch tự hết hạn.

## Nối MoMo

1. Lấy **Partner Code**, **Access Key** và **Secret Key** trong trang MoMo dành cho doanh nghiệp.
2. Trong app: **Kênh thanh toán** → chọn MoMo → nhập ba giá trị trên và địa chỉ API (có ghi sẵn dưới ô nhập).
3. Không cần khai báo webhook: app gửi URL nhận kết quả kèm mỗi giao dịch. `PUBLIC_URL` phải là HTTPS truy cập được từ Internet.
4. Trả thử một khoản rồi kiểm tra trang **Thanh toán**.

- Địa chỉ thử chỉ dùng được khi **không** đặt `APP_ENV=production`. Hãy thử trên một bản cài riêng.
- Đặt mức tối thiểu và tối đa của kênh theo hợp đồng với MoMo. Ngoài mức cho phép thì MoMo từ chối và lý do nằm trong chi tiết giao dịch.
- Muốn trừ tiền định kỳ từ ví thì phải xin MoMo mở tính năng liên kết ví (Tokenization) rồi nhập thêm **Public Key** ở kênh. Chưa được duyệt thì bước liên kết bị từ chối, còn thanh toán thường không ảnh hưởng. Phần này chưa chạy với MoMo thật: hãy liên kết một ví, trừ thử 1.000 đồng rồi gỡ trước khi mở cho khách. MoMo có hỏi địa chỉ nhận tin khách gỡ liên kết thì đưa địa chỉ webhook của kênh.
- Mã `9000` (MoMo giữ tiền nhưng chưa thu): app không cộng tiền. Mỗi giao dịch app đều yêu cầu MoMo thu ngay; nếu vẫn gặp mã này thì xử lý trong trang của MoMo rồi bấm "Đồng bộ với cổng".

## Nối ZaloPay

1. Lấy **App ID**, **Key 1** và **Key 2** trong trang ZaloPay dành cho merchant.
2. Trong app: **Kênh thanh toán** → chọn ZaloPay → nhập ba giá trị trên và địa chỉ API (có ghi sẵn dưới ô nhập).
3. Không cần khai báo callback: app gửi URL nhận kết quả kèm mỗi giao dịch. `PUBLIC_URL` phải là HTTPS truy cập được từ Internet.
4. Trả thử một khoản rồi kiểm tra trang **Thanh toán**. Thẻ thử có ở `https://docs.zalopay.vn/docs/developer-tools/test-instructions/testing`.

- Địa chỉ thử chỉ dùng được khi **không** đặt `APP_ENV=production`. Hãy thử trên một bản cài riêng.
- ZaloPay chỉ báo khi thanh toán thành công. Khách bỏ dở thì giao dịch tự hết hạn.
- Đơn ZaloPay có hạn tối thiểu 5 phút, kể cả khi giao dịch trong app đặt hạn ngắn hơn. Tiền trả trong lúc đó vẫn được cộng.
- Muốn trừ tiền định kỳ từ ví thì phải ký thêm dịch vụ **Auto Debit** (Wallet Token) với ZaloPay. Chưa ký thì bước liên kết ví bị từ chối, còn thanh toán thường không ảnh hưởng.

## Nối SePay

1. Trong `my.sepay.vn` → **Cổng thanh toán**, lấy **Merchant ID** và **Secret Key**. SePay chỉ hiện Secret Key một lần lúc tạo.
2. Trong app: **Kênh thanh toán** → chọn SePay → nhập hai giá trị trên, địa chỉ API (có ghi sẵn dưới ô nhập) và một **IPN Secret Key** bạn tự đặt, ngẫu nhiên, từ 16 ký tự. Lưu xong kênh sẽ hiện **URL webhook**.
3. Trong SePay → **Cổng thanh toán → Cấu hình → IPN**: dán URL webhook, chọn kiểu xác thực `SECRET_KEY` và nhập đúng chuỗi đã đặt.
4. Trả thử một khoản rồi kiểm tra trang **Thanh toán**. Khách chọn QR chuyển khoản, QR NAPAS hoặc thẻ ở trang của SePay, tuỳ cách nào bạn đã bật bên đó.

- Môi trường thử (`pgapi-sandbox.sepay.vn`, khoá `spsk_test_…`) chỉ dùng được khi **không** đặt `APP_ENV=production`. Hãy thử trên một bản cài riêng.
- SePay không ký nội dung IPN, chỉ gửi kèm khoá. Vì vậy app không tin số tiền trong IPN mà luôn hỏi lại SePay trước khi ghi nhận.
- Đơn SePay không có hạn. Khách trả sau khi giao dịch trong app hết hạn thì vẫn được ghi nhận.
- **Hoàn tiền:** SePay chỉ cho huỷ **trọn** một khoản trả bằng **thẻ**, trước giờ quyết toán của ngày. Khoản chuyển khoản, hoàn một phần hoặc thẻ đã quyết toán thì tự trả lại khách rồi bấm **Ghi lại**.

## Nối PayPal

Chỉ nhận **USD**, số tiền tính bằng cent: `1000` là 10 USD. PayPal không nhận VND.

1. Trong trang PayPal Developer, tạo một **REST App** đứng tên bạn rồi lấy **Client ID** và **Client secret**. Muốn app biết khi khách khiếu nại thì bật thêm **Customer disputes** cho App đó.
2. Trong app: **Kênh thanh toán** → chọn PayPal → nhập hai giá trị trên và địa chỉ API (có ghi sẵn dưới ô nhập), để trống **Webhook ID** rồi lưu. Kênh sẽ hiện **URL webhook**.
3. Trong App → **Webhooks**, thêm URL đó với các sự kiện `CHECKOUT.ORDER.APPROVED` và mọi sự kiện thuộc `PAYMENT.CAPTURE`, `PAYMENT.REFUND`, `CUSTOMER.DISPUTE`. PayPal chỉ gửi tới HTTPS cổng 443.
4. Chép **Webhook ID** PayPal vừa cấp vào kênh. Trước bước này kênh từ chối mọi thanh toán.
5. Trả thử bằng một tài khoản người mua của Sandbox rồi kiểm tra trang **Thanh toán**.

- Địa chỉ thử (`api-m.sandbox.paypal.com`) chỉ dùng được khi **không** đặt `APP_ENV=production`. Hãy thử trên một bản cài riêng.
- Khách đồng ý trên trang PayPal rồi app mới ra lệnh thu. Giao dịch đã hết hạn, hoặc thanh toán đã được trả bằng cách khác, thì app không thu nữa và khách không mất tiền.
- Chữ ký webhook của PayPal không bảo vệ được nội dung, nên app luôn hỏi lại PayPal trước khi ghi nhận.
- PayPal cho hoàn tiền trong 180 ngày kể từ lúc thu.

## Nối Stripe

1. Trong trang Stripe, tạo **secret key** (`sk_…`). An toàn hơn là khoá giới hạn (`rk_…`) chỉ có quyền ghi Checkout Sessions, thêm quyền ghi Refunds nếu muốn hoàn tiền từ app và quyền đọc Disputes để biết khách khiếu nại. Nếu dùng lưu thẻ và trừ định kỳ thì thêm quyền ghi Customers, PaymentIntents, PaymentMethods và đọc SetupIntents.
2. Trong app: **Kênh thanh toán** → chọn Stripe, chọn tiền tệ (VND hoặc USD), nhập khoá, để trống **Webhook signing secret** rồi lưu. Kênh sẽ hiện **URL webhook**.
3. Trong Stripe Workbench → **Webhooks**, thêm URL đó với các sự kiện: `checkout.session.completed`, `checkout.session.expired`, `checkout.session.async_payment_succeeded`, `checkout.session.async_payment_failed`, `refund.created`, `refund.updated`, `refund.failed`, `charge.dispute.created`, `charge.dispute.updated`, `charge.dispute.closed`, `charge.dispute.funds_withdrawn`, `charge.dispute.funds_reinstated`.
4. Chép khoá `whsec_…` Stripe vừa cấp vào kênh. Trước bước này kênh từ chối mọi thanh toán.
5. Với khoá thử, trả bằng thẻ `4242 4242 4242 4242`, ngày hết hạn trong tương lai và CVC bất kỳ, rồi kiểm tra trang **Thanh toán**.

- Khoá thử chỉ dùng được khi **không** đặt `APP_ENV=production`. Hãy thử trên một bản cài riêng.
- Số tiền của kênh USD tính bằng cent: `1000` là 10 USD. Stripe đòi tối thiểu tương đương khoảng 0,50 USD.
- Trang thanh toán Stripe có hạn tối thiểu 30 phút, dài hơn hạn 15 phút của giao dịch trong app. Tiền trả sau khi giao dịch hết hạn vẫn được cộng.

## Lưu thẻ và trừ thẻ định kỳ

Hiện có kênh **Stripe**, **MoMo** và **ZaloPay** (cùng cổng giả lập) hỗ trợ. Số thẻ do Stripe giữ; app chỉ lưu mã tham chiếu, 4 số cuối và ngày hết hạn. Với MoMo và ZaloPay, "thẻ" là ví đã liên kết: `brand` là `momo` hoặc `zalopay`, `last4` là 4 số cuối điện thoại và không có ngày hết hạn. Cả hai ví đều phải duyệt tính năng này cho bạn trước. Key phải có quyền `card:charge`:

```sh
bin/server create-api-key -merchant shop-a -name may-chu -bearer \
  -scopes checkout:create,payment:read,card:charge -daily-limit VND=10000000

H="Authorization: Bearer $API_KEY"; A=localhost:8080/api/v1
# 1. Lấy setup_url rồi chuyển khách tới đó nhập thẻ. Không trừ tiền.
curl $A/cards -H "$H" -d '{"account_ref":"user-42","channel":"stripe-main"}'
# 2a. Trừ thẻ ngay, ví dụ khi khách sắp hết credit
curl $A/payments -H "$H" -d '{"request_id":"nap-1","amount":200000,"currency":"VND","account_ref":"user-42","card_id":"card_…"}'
# 2b. Hoặc trừ 100.000 mỗi tháng (every: day, week, month)
curl $A/autopays -H "$H" -d '{"request_id":"auto-1","account_ref":"user-42","card_id":"card_…","every":"month","amount":100000}'
```

- Mỗi kỳ sinh một thanh toán và gửi `payment.paid` hoặc `payment.failed`.
- Dừng, chạy lại, huỷ lịch và gỡ thẻ làm được qua API hoặc ở tab **Thẻ và định kỳ**. Muốn đổi số tiền thì huỷ rồi tạo lại.
- Trừ thẻ lỗi thì thử lại sau 24 giờ. Lỗi 3 lần liên tiếp, thẻ hết hạn, khách gỡ liên kết ví hoặc ngân hàng đòi xác thực thì lịch tạm dừng và gửi `autopay.paused`. Khi đó hãy mời khách lưu lại thẻ và tạo lịch mới.
- **Bạn phải có sự đồng ý của khách** trước khi trừ thẻ tự động: nêu rõ số tiền, khi nào trừ và cách huỷ, và giữ lại bằng chứng. Stripe yêu cầu điều này.
- Thẻ thử của Stripe: `4242 4242 4242 4242` trừ được; `4000 0027 6000 3184` luôn đòi xác thực nên lịch sẽ tạm dừng; `4000 0000 0000 0341` lưu được nhưng trừ thì bị từ chối.

## Webhook về hệ thống của bạn

Đặt URL ở tab **Webhook**; khoá ký hiện ra một lần. Cách kiểm tra chữ ký và các điều phải làm khi nhận tin nằm ở [docs/INTEGRATION.md](docs/INTEGRATION.md#5-nhận-webhook), code mẫu ở các SDK [Node](sdk/node/README.md), [Python](sdk/python/README.md), [PHP](sdk/php/README.md).

- Tin lỗi được gửi lại tối đa 10 lần trong khoảng 11 giờ, sau đó nằm ở mục "không gửi được" để gửi lại bằng tay.
- Bấm **Đổi khoá ký** thì trong 48 giờ mỗi tin được ký bằng cả hai khoá. Nếu khoá cũ đã lộ, bấm **Ngừng khoá cũ ngay**.

## Hoàn tiền

Hoàn toàn bộ hoặc một phần ở trang giao dịch, trong WooCommerce, hoặc qua [API](docs/INTEGRATION.md#7-hoàn-tiền). Tiền về lại đúng người đã trả, lấy từ tài khoản của bạn ở cổng.

- Mỗi lần hoàn chỉ gửi sang cổng **một lần**. Mất phản hồi thì app hỏi lại cổng chứ không gửi lại.
- VNPAY không cho tra riêng từng lần hoàn. Mất phản hồi thì xem trên trang của VNPAY rồi bấm kết luận ở trang giao dịch.
- payOS không có API hoàn tiền.
- Stripe có thể báo thành công rồi vài ngày sau ngân hàng của khách trả lại tiền. Lần hoàn khi đó đổi thành "Không hoàn được" và website nhận `refund.failed`.
- **Hoàn trên trang của cổng:** với Stripe, PayPal và SePay, app tự ghi nhận. Với VNPAY và MoMo, đối soát báo "Đã hoàn hoặc khiếu nại". ZaloPay và payOS không báo. Ở ba trường hợp sau hãy bấm **Ghi lại** ở trang giao dịch, để app không cho hoàn lần nữa và website được báo.
- **Khách khiếu nại với ngân hàng (chargeback)** qua Stripe thì hiện ngay ở trang **Thanh toán**, kèm hạn trả lời, và gửi email. Bạn trả lời trên trang của Stripe. Kênh Stripe tạo trước bản này phải thêm các sự kiện `refund.…` và `charge.dispute.…` ở trên vào webhook, và thêm quyền đọc Disputes cho khoá `rk_`.
- Webhook mất thì nút **Hỏi cổng về hoàn tiền và khiếu nại** ở trang giao dịch, hoặc một lượt đối soát cho kỳ đó, lấy lại được.
- Phần hoàn tiền của MoMo dựa vào một thư viện bên thứ ba, chưa đối chiếu được với tài liệu chính thức. Hãy thử với một khoản nhỏ trước.

## Báo cáo

Tab **Báo cáo** của mỗi merchant cộng tiền thu, tiền hoàn, tiền mất vì khiếu nại và tỉ lệ trả thành công theo ngày, kênh hoặc website, tối đa 366 ngày một lần, tải được CSV. Tiền thu tính theo ngày tiền về; phí của cổng không nằm ở đây.

## Dữ liệu của người trả tiền

Tab **Dữ liệu khách** (cần quyền Quản trị):

- **Thời hạn giữ.** Mặc định giữ mãi. Đặt từ 90 ngày trở lên thì khoản quá hạn được ẩn danh: xoá mã khách, nội dung, URL quay về, lý do hoàn và tin gốc; giữ số tiền, trạng thái, mã yêu cầu, mã giao dịch. Khoản đang chờ, đang hoàn hoặc đang bị khiếu nại thì để lại. Webhook đã gửi cũng bị xoá theo.
- **Tải về hoặc ẩn danh một khách** theo đúng mã khách mà ứng dụng của bạn gửi lên (`account_ref`). Ẩn danh thì gỡ luôn thẻ đã lưu ở phía cổng và dừng lịch trừ thẻ.

Còn lại ngoài tầm của app: bản sao lưu cũ (cho tới khi bạn xoá), dữ liệu ở cổng thanh toán, lý do hoàn tiền mà người quản trị gõ vào và nằm trong Nhật ký. Đừng đặt tên hay số điện thoại của khách vào `request_id`, vì mã này được giữ lại.

### Tải toàn bộ dữ liệu, đóng cửa hàng

Tab **Dữ liệu khách** → **Tải toàn bộ dữ liệu hoặc đóng cửa hàng**, cho người có quyền Quản trị.

- **Tải dữ liệu**: một file ZIP, mỗi bảng là một file JSON theo dòng, lấy tại cùng một thời điểm. Không có key cổng, API key và khoá ký.
- **Đóng**: ngừng nhận khoản mới ngay. Trong 7 ngày vẫn xem, hoàn tiền và đổi ý được. Sau đó app gỡ thẻ ở phía cổng, rồi xoá key cổng, API key, khoá ký, khoá mã hoá riêng của cửa hàng và mọi thông tin về khách. Thành viên không còn cửa hàng nào khác thì tài khoản cũng bị xoá.
- Còn khoản chờ trả, giao dịch lệch tiền chưa duyệt, hay lần hoàn tiền chưa có kết quả thì app chờ xong mới xoá và gửi email báo.
- Ở lại: tên và mã cửa hàng, số tiền, trạng thái, mã giao dịch và nhật ký thao tác (có email người thao tác). Bản sao lưu cũ vẫn còn dữ liệu cho tới khi hết hạn giữ.
- Cửa hàng đang bị khoá không tự đóng được.

## Giám sát

Tiến trình nền tự xem hệ thống mỗi phút. Sự cố mới thì gửi email, hết thì báo hết; cùng một chuyện không báo lại trong 6 giờ.

| Sự cố | Ai nhận |
|---|---|
| Tác vụ nền bị dừng, webhook ứ quá 10 phút, cổng không trả lời, sao lưu ngừng, email không gửi được | Quản trị nền tảng, ở trang **Hệ thống** |
| Website không nhận được tin, cổng từ chối liên tiếp mọi yêu cầu của một kênh (thường do sai key) | Quản trị của merchant đó, ở trang **Thanh toán** |

- **`/status`** là trang trạng thái cho mọi người xem, kèm lịch sử 14 ngày, không có tên hay chuyện riêng của merchant nào. Đặt thông báo bảo trì ở trang **Hệ thống**.
- **Phải có thêm một dịch vụ theo dõi từ bên ngoài** gọi `/status.json` mỗi phút và báo khi không thấy `"ok":true`. Tiến trình nền chết thì không tự gửi được email về chính nó.
- **`/metrics`** cho Prometheus, mở khi có `METRICS_TOKEN`, đọc bằng `Authorization: Bearer …`. Số `pgw_http_*` là của riêng từng tiến trình, còn lại là của cả hệ thống nên chỉ lấy từ một tiến trình. Nên cảnh báo khi `pgw_database_up` bằng 0, `pgw_worker_seen_seconds` trên 300, hoặc tỉ lệ `5xx` tăng.

## Nâng cấp từ bản có ví

Bản đầu của dịch vụ giữ số dư cho khách. Phần đó đã bỏ: app chỉ là cầu nối, số dư do ứng dụng của bạn giữ. Khi nâng cấp:

- `/api/v1/topups`, `/api/v1/wallets` và quyền `wallet` không còn. Hãy chuyển sang `/api/v1/payments` và tự cộng số dư khi nhận `payment.paid`.
- Lịch tự nạp theo ngưỡng bị huỷ. Lịch trừ thẻ hằng tháng, tuần, ngày của merchant từng dùng ví được **tạm dừng**, để không thu tiền của khách mà không cộng vào đâu. Bật lại ở tab **Thẻ và định kỳ** sau khi ứng dụng của bạn đã tự cộng.
- Khoản nạp còn dở lúc nâng cấp vẫn được theo dõi tới khi có kết quả và vẫn gửi webhook `topup.…` như cũ.
- Dữ liệu cũ còn nguyên trong database, không ai ghi vào nữa. Xem số dư và lịch sử:

```sql
SELECT set_config('pgw.merchant', '*', false);
SELECT m.code, w.account_ref, w.currency, w.balance FROM wallets w JOIN merchants m ON m.id = w.merchant_id ORDER BY 1, 2;
SELECT w.account_ref, l.created_at, l.amount, l.balance_after, t.ref AS nap, d.request_id AS tru, r.request_id AS hoan
  FROM ledger_entries l JOIN wallets w ON w.id = l.wallet_id LEFT JOIN transactions t ON t.id = l.transaction_id
  LEFT JOIN wallet_debits d ON d.id = l.debit_id LEFT JOIN debit_refunds r ON r.id = l.refund_id ORDER BY l.id;
```

## Đối soát

- **Qua API**: hỏi cổng từng giao dịch trong kỳ. Lượt hằng ngày chạy cho **ngày hôm qua**; nếu máy chủ dừng nhiều ngày, các ngày cũ hơn phải chạy tay.
- **Qua file**: tải CSV (UTF-8, tối đa 10 MB), kiểm tra cột được đoán sẵn và giá trị trạng thái nghĩa là thành công, rồi chạy. Kỳ được chọn phải đúng với kỳ của file.
- Đối soát chỉ báo chênh lệch, không tự sửa giao dịch. File gốc được lưu cùng lượt đối soát.

## Kiểm thử

```sh
TEST_DATABASE_URL='postgres://postgres@localhost:5432/postgres' go test -race ./...
```

Bộ kiểm thử cho plugin viết bằng ngôn ngữ khác: xem [docs/INTEGRATION.md](docs/INTEGRATION.md#8-bộ-kiểm-thử-chung).

Test tạo và xoá database riêng (`pgw_test_*`). Không đặt biến này thì test tích hợp bị bỏ qua.

CI đòi mọi câu lệnh Go và mọi dòng của SDK, plugin và JavaScript ở trình duyệt đều phải được chạy tới. Kiểm tra phần Go trên máy mình:

```sh
TEST_DATABASE_URL='postgres://postgres@localhost:5432/postgres' go test -p 2 -coverpkg=./... -coverprofile=cover.out ./...
scripts/check-coverage.sh cover.out     # in những hàm còn thiếu
```

Phủ hết không có nghĩa là hết lỗi: các cổng trong bài thử là máy chủ giả dựng theo tài liệu của từng cổng. Các đường lỗi của database được thử bằng cách làm hỏng lần lượt từng câu truy vấn (`internal/testdb/fault.go`).

Thử gói private từ đầu tới cuối (cài, sao lưu, khôi phục, nâng cấp), cần Docker:

```sh
docker build --build-arg VERSION=a -t pgw:a . && docker build --build-arg VERSION=b -t pgw:b .
scripts/smoke-private.sh pgw:a pgw:b
```

## Phát hành

Đẩy tag dạng `v1.2.3`. GitHub Actions chạy lại mọi kiểm tra, build image cho amd64 và arm64, ký image và gói cài bằng cosign, kèm SBOM, rồi tạo **bản nháp** phát hành để bạn xem trước khi công bố. Lần đầu, vào trang package trên GitHub đổi image sang công khai để người khác tải được.
