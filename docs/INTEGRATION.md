# Nối ứng dụng của bạn với PaymentGateway

Dành cho người viết plugin hoặc nối thẳng bằng HTTP, ngôn ngữ nào cũng được.

**Đã có sẵn:** cửa hàng WooCommerce thì cài [plugin](../plugins/woocommerce/README.md), không cần viết code; WHMCS có [module](../plugins/whmcs/README.md). Ứng dụng tự viết thì dùng [SDK PHP](../sdk/php/README.md), [SDK Node](../sdk/node/README.md) hoặc [SDK Python](../sdk/python/README.md).

- Toàn bộ API và webhook: [api/openapi.json](api/openapi.json) (OpenAPI 3.1)
- Mẫu chữ ký để thử hàm của bạn: [api/vectors.json](api/vectors.json)
- Ứng dụng mẫu: [PHP](../examples/php), [Node](../examples/node), [Python](../examples/python). Ngôn ngữ khác thì đọc SDK Python, một file và chỉ dùng thư viện chuẩn

## 1. Chuẩn bị trong trang quản trị

1. **Kênh thanh toán**: nhập key cổng đứng tên bạn. Key cổng không bao giờ nằm trong plugin.
2. **Tích hợp**: khai tên miền được đưa khách về. Nếu bán credit thì đặt quy tắc quy đổi.
3. **API key**: tạo key cho plugin. Mặc định key chỉ tạo và xem được thanh toán, **không hoàn tiền và không trừ được thẻ đã lưu**, và phải ký từng yêu cầu. Nên giới hạn theo IP máy chủ của bạn.
4. **Webhook**: đặt URL HTTPS nhận kết quả và cất khoá ký.

Bước 2 đến 4 có thể thay bằng **nút Kết nối** trong plugin của bạn, xem ngay dưới đây.

API key và khoá webhook chỉ để ở máy chủ, không đưa vào trình duyệt hay ứng dụng điện thoại.

### Nút Kết nối

Người bán bấm một nút trong plugin, đăng nhập PaymentGateway, đồng ý, rồi quay lại là dùng được. Không phải chép khoá nào.

1. **Máy chủ** của bạn tạo hai chuỗi ngẫu nhiên từ 16 đến 200 ký tự `A-Z a-z 0-9 _ -`: `verifier` và `state`. Cất cả hai ở máy chủ, gắn với phiên của người đang bấm. Tính `challenge = base64url(sha256(verifier))`, bỏ dấu `=`.
2. Chuyển trình duyệt tới `GET {core}/connect` với các tham số:

   | Tham số | Ý nghĩa |
   |---|---|
   | `site` | Địa chỉ website, ví dụ `https://shop.example` |
   | `webhook_url`, `return_url` | Phải cùng tên miền với `site` |
   | `state`, `challenge` | Từ bước 1 |
   | `scope` | Cách nhau bằng dấu cách. Luôn có `checkout:create payment:read`; xin thêm được `payment:refund` |
   | `name`, `platform` | Tên website và nền tảng, để người đồng ý nhận ra |

3. Người bán đồng ý thì trình duyệt về `return_url?code=pgc_…&state=…`. Huỷ thì về kèm `error=access_denied`. **So `state` với chuỗi đã cất trước khi làm gì tiếp**, nếu không người khác có thể nối website của bạn vào tài khoản của họ và nhận tiền thay bạn.
4. Máy chủ của bạn gọi `POST {core}/connect/token` với `{"code": "…", "verifier": "…"}`, nhận `api_key`, `webhook_secret`, `merchant`, `site`, `scopes`. Mã sống 5 phút và mất ngay sau lần thử đầu tiên, dù đúng hay sai.

Đọc `scopes` trong câu trả lời: người bán có thể không cho quyền hoàn tiền.

Key nhận theo cách này khác key tạo tay:

- Chỉ thấy thanh toán do chính website đó tạo, và chỉ nhận webhook của các thanh toán đó. Không dùng được thẻ đã lưu và `/transactions`.
- Kết nối lại cùng một `site` thì key cũ hết hiệu lực ngay; đơn cũ vẫn thấy.
- Ngắt bằng `DELETE /api/v1/connection`, hoặc người bán bấm **Ngắt kết nối** ở tab **Tích hợp**.

SDK PHP làm sẵn các bước này trong lớp `Connect`.

## 2. Chọn cách tích hợp

Mọi cách dưới đây dùng chung key cổng, webhook và trang quản trị, và có thể dùng song song.

| Cách | Khách trả tiền ở đâu | Bạn phải làm | Hợp với |
|---|---|---|---|
| **Trang của core** (mặc định) | Trang chọn cổng của core, rồi trang của cổng | Chuyển khách tới `checkout_url` | Website, plugin |
| **Giao diện của bạn** (`flow: direct`) | Giao diện của bạn, rồi trang của cổng hoặc mã QR | Tự vẽ danh sách kênh, tự mở link hoặc vẽ QR | Ứng dụng điện thoại, máy bán hàng, trang đặt hàng riêng |
| **Nhúng iframe** | Khung trong trang của bạn, rồi trang của cổng | Đặt một thẻ `<iframe>` | Muốn khách chọn cổng mà chưa rời trang |
| **Cửa sổ bật lên** | Cửa sổ trong trang của bạn, trang của cổng ở tab khác | Thêm một đoạn script và một thuộc tính | Muốn khách không rời giỏ hàng |
| **Link thanh toán** | Link hoặc mã QR bạn gửi cho khách | Không viết code, tạo ở tab **Link** | Bán qua tin nhắn, thu học phí, đặt cọc |
| **Trừ thẻ hoặc ví đã lưu** (Stripe, MoMo, ZaloPay) | Khách không cần thao tác | `card_id`, hoặc đặt lịch bằng `/autopays` | Trả định kỳ, sắp hết credit |

Ở cách nào thì khách cũng nhập thông tin thẻ, mật khẩu ngân hàng trên trang của cổng. Đừng tự làm ô nhập số thẻ.

### Giao diện của bạn

1. `GET /api/v1/channels` để lấy các kênh đang bật.
2. Khách chọn xong, máy chủ của bạn tạo thanh toán:

```json
{"request_id": "order-1042", "amount": 100000, "currency": "VND", "flow": "direct",
 "channel": "payos-main", "client_ip": "203.0.113.9", "return_url": "https://shop.example/xong"}
```

3. Câu trả lời có `next_action`. Có `qr_data` thì vẽ mã QR từ chuỗi này (hiện payOS và ZaloPay cấp); nếu không thì mở `url`.
4. Hết `expires_at`, hoặc khách muốn đổi kênh, thì tạo thanh toán mới với `request_id` mới. Kiểu này chỉ có **một lần thử** cho mỗi thanh toán.
5. Trả xong, khách được đưa thẳng về `return_url`. Kết quả vẫn lấy từ webhook như mọi cách khác.

`status` là `failed` ngay trong câu trả lời nghĩa là cổng không cấp được link. Ghi `client_ip` là IP của khách, không phải của máy chủ bạn.

**Ứng dụng điện thoại** gọi máy chủ của bạn, không gọi thẳng core vì API key không được nằm trong ứng dụng. Mở `url` hoặc `checkout_url` bằng trình duyệt của máy, và dùng liên kết `https` của ứng dụng (App Link, Universal Link) làm `return_url`.

### Nhúng iframe

Khai tên miền và bấm **Cho nhúng** ở tab **Tích hợp**, rồi thêm `?embed=1` vào `checkout_url`:

```html
<iframe src="https://pay.example.com/pay/pay_…?embed=1" title="Chọn cách thanh toán" width="100%" height="420"></iframe>
```

Chỉ tên miền đã khai mới nhúng được. Khi khách chọn cổng, cả trang chuyển sang cổng vì các cổng không cho nhúng, rồi khách quay về `return_url`.

### Cửa sổ bật lên

Bật **Cho nhúng** như trên, rồi thêm vào trang của bạn:

```html
<script src="https://pay.example.com/pay/checkout.js" defer></script>
<a href="{checkout_url}" data-paymentgateway>Thanh toán</a>
```

Bấm nút thì trang chọn cổng hiện ngay trên trang của bạn. Khách chọn cổng, trang của cổng mở ở tab mới; trả xong, khách đóng tab và thấy kết quả trong cửa sổ. Script không tải được thì nút vẫn là liên kết bình thường.

Biết khi nào khách đóng cửa sổ để hỏi lại **máy chủ của bạn**:

```js
document.addEventListener('paymentgateway:close', () => hỏiMáyChủĐơnĐãTrảChưa());
// hoặc mở bằng hàm
PaymentGateway.open(checkoutUrl, { onClose: () => hỏiMáyChủĐơnĐãTrảChưa() });
```

- Script không có khoá nào, không gửi tin gì ra ngoài và **không biết khách đã trả hay chưa**. Đừng coi việc đóng cửa sổ là đã trả tiền.
- Script chạy trong trang của bạn, với mọi quyền của trang. Muốn chắc nó không tự đổi thì chép về máy chủ của bạn, hoặc đặt `integrity` và cập nhật lại sau mỗi lần nâng cấp core.
- Trang có CSP thì thêm địa chỉ core vào `script-src` và `frame-src`.

### Link thanh toán

Webhook giống hệt các cách khác, thêm `link_id`. `request_id` do core đặt và bắt đầu bằng `link:`, nên hãy nhận đơn theo `account_ref` hoặc `link_id`. `account_ref` **do khách tự gõ** nếu link có hỏi khách: chỉ dùng để cộng tiền cho mã đó, đừng coi là đã đăng nhập.

### Máy chủ không nhận được webhook

Hỏi lại `GET /api/v1/payments/{id}` vài giây một lần khi khách đang chờ, và một lần nữa sau khi hết hạn vì tiền có thể về muộn.

## 3. Luồng

Phần này viết cho cách mặc định; bước 3 đến 5 giống nhau ở mọi cách.

1. Máy chủ của bạn gọi `POST /api/v1/payments` với `request_id`, `amount`, `currency`.
2. Chuyển khách tới `checkout_url`. Khách chọn cổng và trả tiền; tiền về thẳng tài khoản của bạn.
3. Webhook `payment.paid` tới máy chủ của bạn.
4. Kiểm tra chữ ký, rồi gọi `GET /api/v1/payments/{id}`. Chỉ giao hàng khi `status` là `paid` và `request_id`, `amount`, `paid_amount`, `currency` đều khớp đơn.
5. Khách quay về `return_url` kèm `payment_id` và `status`. Hai tham số này **chỉ để hiển thị**, ai cũng sửa được trên URL.

Số tiền là số nguyên theo đơn vị nhỏ nhất: `100000` VND là 100.000 đồng, `1234` USD là 12,34 USD.

### request_id

- Suy ra từ mã đơn, ví dụ `order-1042`. Mất mạng thì gửi lại **nguyên mã và nguyên nội dung**: bạn nhận lại đúng thanh toán cũ. Cùng mã mà khác nội dung thì bị từ chối (`request_id_conflict`).
- Thanh toán đã `failed` hoặc `expired` mà khách muốn trả lại thì dùng mã mới, ví dụ `order-1042-2`. Đừng quên mã cũ: tiền có thể về muộn và khoản cũ chuyển thành `paid`.

### Trạng thái

| `status` | Nghĩa | Bạn làm gì |
|---|---|---|
| `pending` | Chờ khách trả | Chờ |
| `paid` | Cổng đã xác nhận | So khớp rồi giao hàng |
| `failed`, `expired` | Chưa thu được | Cho khách trả lại; vẫn có thể thành `paid` |
| `review` | Tiền về nhưng lệch số, chờ người duyệt | Đừng giao hàng |

Khoản `review` được duyệt thì thành `paid` với `paid_amount` khác `amount`. Hãy để người của bạn quyết định, đừng tự giao.

## 4. Ký yêu cầu

API key có dạng `pgs_<id>_<bí mật>`. Mỗi yêu cầu gửi bốn header:

| Header | Giá trị |
|---|---|
| `X-Key-Id` | `<id>`, phần giữa của key |
| `X-Timestamp` | Giây Unix, lệch không quá 5 phút |
| `X-Nonce` | Chuỗi ngẫu nhiên 16 đến 64 ký tự, **mới cho mỗi lần gửi**, kể cả khi gửi lại |
| `X-Signature` | HMAC-SHA256 dạng hex chữ thường, khoá là **nguyên chuỗi API key** |

Chuỗi được ký gồm sáu dòng nối bằng `\n`, không có `\n` ở cuối:

```text
v1
<X-Timestamp>
<X-Nonce>
<PHƯƠNG THỨC>
<đường dẫn kèm query, đúng như gửi đi>
<sha256 của nội dung, dạng hex; nội dung rỗng thì là sha256 của chuỗi rỗng>
```

Nếu core đứng sau reverse proxy, proxy không được sửa đường dẫn hay query.

## 5. Nhận webhook

Header `X-Signature` có dạng `t=<giây>,v1=<hex>`. Chữ ký là HMAC-SHA256 của `<t>.<nguyên văn nội dung>`, khoá là nguyên chuỗi `whsec_…`.

1. Kiểm tra chữ ký trên **nguyên văn** nội dung, trước khi đọc JSON, bằng hàm so sánh thời gian cố định.
2. Từ chối tin có `t` lệch quá 5 phút.
3. Trong 48 giờ sau khi đổi khoá, header có **hai phần `v1`**; một phần khớp là đủ.
4. Một tin có thể tới nhiều lần, cả cùng lúc. Giao hàng bằng một thao tác chỉ thành công một lần, ví dụ `UPDATE … SET paid=1 WHERE id=? AND paid=0`.
5. Không dựa vào thứ tự tin. Đơn đã trả thì bỏ qua `expired`, `failed` tới sau.
6. Webhook có thể tới **trước** khi bạn nhận câu trả lời tạo thanh toán. Hãy tìm đơn theo `request_id`.
7. Trả 2xx trong 10 giây. Loại sự kiện và trường chưa biết thì bỏ qua và vẫn trả 2xx.

| Loại | Khi nào |
|---|---|
| `payment.paid` | Đã thu tiền |
| `payment.failed`, `payment.expired` | Chưa thu được |
| `payment.review` | Tiền về nhưng lệch, chờ người của bạn duyệt. Đừng giao hàng; kết luận tới sau bằng `payment.paid` hoặc `payment.failed` |
| `payment.duplicate` | Khách trả hai lần; hoàn `duplicate_amount` cho khách ở trang quản trị |
| `payment.disputed` | Chủ thẻ khiếu nại với ngân hàng, hoặc khiếu nại đổi trạng thái; xem `disputes` |
| `refund.succeeded`, `refund.failed` | Một lần hoàn tiền có kết quả, kể cả lần làm trên trang của cổng. `refund.failed` có thể tới sau `refund.succeeded` |
| `card.saved`, `autopay.paused` | Lưu thẻ xong; lịch trừ thẻ bị dừng |
| `ping` | Bấm **Gửi thử** |

## 6. Credit

Số dư credit do **bạn** giữ. Core chỉ tính, khoá và báo.

1. `POST /api/v1/credit_quotes` để hiện trước số credit.
2. Tạo thanh toán kèm `"credit": {}` để tính theo quy tắc đã đặt, hoặc `"credit": {"amount": 1200, "unit": "xu"}` nếu bạn tự tính. Số credit được khoá từ lúc này.
3. Khi `paid`, cộng `credit.amount` cho khách, dùng `id` của thanh toán để không cộng hai lần.
4. Gọi `POST /api/v1/payments/{id}/credit_ack`. Chưa gọi thì trang quản trị cảnh báo, để không khách nào mất credit mà không ai biết.

**Tiền trả lại thì credit cũng phải thu lại.** Khi một lần hoàn thành công hoặc bạn thua khiếu nại, core tính lại số credit khách còn được giữ theo đúng quy tắc đã khoá, nên khách không giữ được mức thưởng của số tiền đã lấy lại:

- `credit_returned` trong thanh toán là **tổng** phải thu lại. Cách chắc chắn nhất là luôn đưa số đã thu lại của đơn về bằng con số này; nhận tin lặp cũng không sai.
- `credit_change` trong tin `refund.…` là phần đổi của riêng lần đó: `-500` là thu lại 500, `500` là trả lại 500 vì tiền hoàn quay về bạn.
- Khách đã tiêu hết credit thì xử lý thế nào là việc của bạn; core không biết số dư.

Khách sắp hết credit thì tự trừ thẻ đã lưu bằng `POST /api/v1/payments` kèm `card_id`. Việc này cần một key **khác**, có quyền `card:charge` và hạn mức mỗi ngày, đặt ở máy chủ của bạn chứ không trong plugin.

## 7. Hoàn tiền

`POST /api/v1/payments/{id}/refunds` trả tiền từ tài khoản của bạn ở cổng về đúng ví, thẻ hoặc tài khoản khách đã dùng. Người quản trị cũng hoàn được ở trang giao dịch, không cần viết code.

```json
{"request_id": "order-1042-hoan-1", "amount": 40000, "reason": "Trả hàng"}
```

1. Key phải có quyền `payment:refund` kèm **hạn mức mỗi ngày**. Lộ key thì kẻ xấu không lấy được tiền, nhưng có thể hoàn bừa các đơn đã giao, nên hãy đặt hạn mức sát nhu cầu.
2. `request_id` là mã của **lần hoàn**, không phải mã đơn. Ghi mã này vào database **trước khi gọi**. Mất câu trả lời thì gửi lại nguyên mã đó; dùng mã mới là khách có thể được hoàn hai lần.
3. `status` là `pending` nghĩa là cổng chưa cho biết kết quả. Chờ `refund.succeeded` hoặc `refund.failed`, có thể mất vài ngày với ngân hàng. Khoản đang chờ vẫn tính là đã hoàn khi xét số còn lại.
4. Hoàn nhiều lần được. Vượt số đã thu thì nhận `refund_exceeds_payment`; cổng không có API hoàn tiền thì nhận `not_refundable`.
5. Thanh toán vẫn `paid` sau khi hoàn; xem `refunded_amount`.
6. Ngân hàng của khách có thể trả lại tiền hoàn sau vài ngày. Khi đó lần hoàn đổi từ `succeeded` sang `failed` và bạn nhận `refund.failed`; khách chưa có tiền, hãy hoàn bằng cách khác.

### Hoàn ở nơi khác và khiếu nại

| Cổng | Hoàn trên trang của cổng | Khiếu nại |
|---|---|---|
| Stripe, PayPal | Tự ghi nhận, có webhook | Tự ghi nhận, có webhook |
| SePay | Tự ghi nhận, có webhook | Cổng không báo qua API |
| VNPAY, MoMo | Đối soát báo "Đã hoàn", người quản trị bấm **Ghi lại** ở trang giao dịch | Cổng không báo qua API |
| ZaloPay, payOS | Cổng không báo; người quản trị tự **Ghi lại** | Cổng không báo qua API |

Khiếu nại đang mở thì không hoàn tiền được nữa: ngân hàng đã giữ tiền, hoàn thêm là mất hai lần. Thua khiếu nại thì số tiền đó tính như đã hoàn.

| Cổng | Hoàn qua API |
|---|---|
| VNPAY | Được. VNPAY không cho tra riêng từng lần hoàn, nên khi mất phản hồi người quản trị phải xem trên trang VNPAY rồi kết luận |
| MoMo, ZaloPay | Được |
| Stripe | Được. Khoá hạn chế `rk_…` cần thêm quyền ghi **Refunds** |
| PayPal | Được, trong 180 ngày kể từ lúc thu |
| SePay | Chỉ hoàn trọn khoản trả bằng thẻ, trước giờ quyết toán của ngày. Trường hợp khác thì lần hoàn thành `failed` |
| payOS | Không có API, hoàn trên trang của payOS |

## 8. Bộ kiểm thử chung

Bộ này đóng vai core, cố tình gây lỗi rồi xem ứng dụng có giao đúng đơn, đúng một lần hay không: chữ ký sai, tin cũ, tin lặp, sai tiền, sai tiền tệ, sai mã đơn, mất câu trả lời, webhook tới sớm và các trường hợp khác. Không cần database. Core giả chỉ có cách mặc định; phần xử lý webhook và giao hàng nó kiểm tra thì dùng chung cho mọi cách.

Ở bản thử nghiệm, ứng dụng mở hai đường dẫn để bộ kiểm thử điều khiển. **Đừng mở chúng ở bản chạy thật.**

| Đường dẫn | Việc |
|---|---|
| `POST /orders` với `{"order_id","amount","currency"}` | Tạo đơn nếu chưa có, tạo thanh toán ở core, trả `{"checkout_url"}`. Core lỗi thì trả mã 5xx. Gọi lại cùng đơn là khách bấm thanh toán lần nữa |
| `GET /orders/{order_id}` | Trả `{"paid": true, "times_paid": 1}`; `times_paid` là số lần đã giao hàng |

```sh
# Ứng dụng mẫu, với khoá cố định của bộ kiểm thử
CORE_URL=http://127.0.0.1:18099 API_KEY=pgs_KITKEYID_chi-dung-cho-bo-kiem-thu \
WEBHOOK_SECRET=whsec_chi-dung-cho-bo-kiem-thu python3 examples/python/app.py &

bin/server conformance -app http://127.0.0.1:9000 -webhook http://127.0.0.1:9000/webhook
```

Ứng dụng giao hàng qua hàng đợi thì tăng `-quiet`, ví dụ `-quiet 5s`, để bộ kiểm thử kịp thấy lỗi giao nhầm. Lệnh thoát với mã khác 0 khi có tình huống chưa đạt, nên dùng được trong CI.
