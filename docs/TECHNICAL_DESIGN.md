# PaymentGateway – Thiết kế kỹ thuật

Trạng thái: **đã chốt, đang triển khai** · Cập nhật: 2026-12-25 · Yêu cầu: [SPEC.md](SPEC.md)

> **Bổ sung 2026-12-27.** Dịch vụ chuyển sang cầu nối thanh toán, xem [mục 11](#11-thanh-toán-không-qua-ví). Ngày 2027-01-02 phần giữ số dư bị bỏ hẳn; các bảng `wallets`, `ledger_entries`, `wallet_debits`, `debit_refunds` còn lại để tra, không ai ghi vào.

## 1. Tổng quan

```mermaid
flowchart LR
  SYS[Hệ thống của bạn] -->|API key| API
  ADM[Admin] -->|Trình duyệt| UI
  subgraph APP[PaymentGateway – một binary Go]
    API[API /api/v1] --> SVC[Dịch vụ thanh toán & quyết toán]
    UI[Giao diện quản trị] --> SVC
    HOOK[Webhook /webhooks/kênh] --> SVC
    JOB[Tác vụ nền] --> SVC
    SVC --> REG[Registry + adapter cổng]
    SVC --> SEC[Mã hoá key]
  end
  SVC --> DB[(PostgreSQL)]
  REG <--> GW[VNPay · MoMo · ZaloPay · payOS · SePay · PayPal · Stripe]
  GW --> HOOK
  JOB -->|Webhook có chữ ký| SYS
```

| Thành phần | Lựa chọn | Lý do |
|---|---|---|
| Kiến trúc | Một khối (monolith), chia module | Quyết toán cần giao dịch database; tách service chỉ thêm rủi ro |
| HTTP | `net/http` chuẩn | Router của Go đã đủ dùng |
| Database | PostgreSQL 16, `pgx/v5`, SQL viết tay | Khoá dòng, ràng buộc unique, `SKIP LOCKED` |
| Hàng đợi | Bảng trong PostgreSQL | Không cần thêm Redis/Kafka; ghi cùng giao dịch với kết quả thanh toán |
| Giao diện | `html/template` nhúng trong binary | Không cần build frontend riêng |
| Migration | File SQL nhúng, chạy khi khởi động, có advisory lock | An toàn khi chạy nhiều bản |

```text
cmd/server/            main và các lệnh quản trị
internal/config/       đọc biến môi trường
internal/secret/       mã hoá, keyring
internal/gateway/      interface, registry
internal/gateway/{vnpay,momo,zalopay,payos,sepay,paypal,stripe,mock}/
internal/store/        kết nối, migration (file SQL nhúng)
internal/payment/      nghiệp vụ lõi và truy vấn: thanh toán, webhook, quyết toán, hoàn tiền
internal/recon/        so khớp API, đọc file CSV
internal/jobs/         quét giao dịch, gửi webhook, đối soát hằng ngày
internal/account/       tài khoản, phiên đăng nhập, vai trò theo merchant
internal/audit/         nhật ký thao tác
internal/mail/          gửi email báo thay đổi
internal/conformance/   core giả để kiểm tra plugin
internal/admin/         giao diện quản trị (chỉ passkey cần JavaScript)
internal/web/           API, webhook, trang thanh toán
internal/webauthn/      kiểm tra passkey
internal/safehttp/      gọi ra ngoài mà không chạm được mạng nội bộ
internal/ops/           tự kiểm tra, số đo, cảnh báo, việc sau khi khôi phục
internal/notify/        gửi webhook có chữ ký về hệ thống của merchant
internal/loop/          vòng lặp của các việc nền
internal/testdb/        database và lỗi giả cho bài thử
```

## 2. Interface cổng thanh toán

```go
type Provider interface {
    Info() Info // mã, tên, tiền tệ hỗ trợ, danh sách trường cấu hình
    CreatePayment(ctx context.Context, cfg Config, req PaymentRequest) (Payment, error)
    ParseWebhook(cfg Config, req WebhookRequest) (Result, error) // phải kiểm tra chữ ký
    WebhookReply(outcome Outcome) Reply                          // mỗi cổng đòi định dạng riêng
    Query(ctx context.Context, cfg Config, q QueryRequest) (Result, error)
}

type Field struct {
    Key, Label, Help, Default string
    Secret, Required          bool
}

type Result struct {
    Ref           string // mã giao dịch nội bộ
    ProviderTxnID string
    Status        Status // paid | pending | failed | not_found
    Amount        int64  // đơn vị nhỏ nhất
    Currency      string
    RawCode       string
}
```

`Info().Fields` điều khiển cả form cấu hình, kiểm tra dữ liệu và việc trường nào phải mã hoá. **Thêm cổng mới** gồm: viết một package, thêm một dòng đăng ký trong registry, thêm test chữ ký. Không cần migration hay sửa giao diện.

Quy tắc cho adapter:

- `Query` chỉ trả `failed` khi cổng nói rõ thanh toán thất bại. Lỗi mạng, sai chữ ký request, mã lạ phải trả `error` hoặc `pending`.
- So sánh chữ ký bằng hàm thời gian hằng định (`hmac.Equal`).
- Kết nối ra ngoài có timeout, giới hạn kích thước phản hồi.

### 2.1 Đặc tả từng cổng

| Cổng | Trường cấu hình (🔒 = mã hoá) | Chữ ký | Mã đơn gửi cổng |
|---|---|---|---|
| VNPay 2.1.0 | `tmn_code`, 🔒`hash_secret`, `pay_url`, `api_url` | HMAC-SHA512, tham số sắp xếp, URL-encode | `vnp_TxnRef = ref` |
| MoMo v2 | `partner_code`, 🔒`access_key`, 🔒`secret_key`, `endpoint` | HMAC-SHA256, chuỗi `key=value` theo thứ tự cố định | `orderId = ref` |
| ZaloPay v2 | `app_id`, 🔒`key1`, 🔒`key2`, `endpoint` | HMAC-SHA256, nối bằng `\|`; key1 cho request, key2 cho callback | `app_trans_id = yymmdd_ref` |
| payOS | `client_id`, 🔒`api_key`, 🔒`checksum_key` | HMAC-SHA256, khoá sắp xếp alphabet, `null` thành rỗng | `orderCode = ref` (số nguyên) |
| SePay | `merchant_id`, 🔒`secret_key`, 🔒`ipn_secret`, `endpoint` | HMAC-SHA256 base64 cho form; Basic Auth cho API; IPN chỉ có khoá trong `X-Secret-Key` | `order_invoice_number = ref` |
| PayPal | `client_id`, 🔒`client_secret`, `webhook_id`, `endpoint` | OAuth2 `client_credentials` cho API; webhook ký RSA-SHA256 trên `id\|giờ\|webhook_id\|CRC32` | `custom_id = invoice_id = ref` |
| Stripe | 🔒`secret_key`, 🔒`webhook_secret` | HMAC-SHA256 trên `t.payload`, lệch giờ tối đa 5 phút | `client_reference_id = ref` |

Chuỗi ký chi tiết:

| Cổng | Thao tác | Dữ liệu ký |
|---|---|---|
| VNPay | querydr request | `RequestId\|Version\|Command\|TmnCode\|TxnRef\|TransactionDate\|CreateDate\|IpAddr\|OrderInfo` |
| VNPay | querydr response | `ResponseId\|Command\|ResponseCode\|Message\|TmnCode\|TxnRef\|Amount\|BankCode\|PayDate\|TransactionNo\|TransactionType\|TransactionStatus\|OrderInfo\|PromotionCode\|PromotionAmount` |
| MoMo | create | `accessKey, amount, extraData, ipnUrl, orderId, orderInfo, partnerCode, redirectUrl, requestId, requestType` |
| MoMo | IPN | `accessKey, amount, extraData, message, orderId, orderInfo, orderType, partnerCode, payType, requestId, responseTime, resultCode, transId` |
| MoMo | query | `accessKey, orderId, partnerCode, requestId` |
| MoMo | create (`linkWallet`) | `accessKey, amount, extraData, ipnUrl, orderId, orderInfo, partnerClientId, partnerCode, redirectUrl, requestId, requestType` |
| MoMo | IPN liên kết ví | như IPN, thêm `callbackToken` sau `amount` và `partnerClientId` sau `orderType` |
| MoMo | tokenization/cbQuery | `accessKey, orderId, partnerClientId, partnerCode, requestId` |
| MoMo | tokenization/bind | `accessKey, callbackToken, orderId, partnerClientId, partnerCode, requestId` |
| MoMo | tokenization/pay | `accessKey, amount, extraData, orderId, orderInfo, partnerClientId, partnerCode, requestId, token` |
| MoMo | tokenization/delete | `accessKey, orderId, partnerClientId, partnerCode, requestId, token` |
| MoMo | tin khách gỡ liên kết | `accessKey, orderId, partnerClientId, partnerCode, requestId, requestType, tokenType` |
| ZaloPay | create | `app_id\|app_trans_id\|app_user\|amount\|app_time\|embed_data\|item` |
| ZaloPay | query | `app_id\|app_trans_id\|key1` |
| ZaloPay | callback | nguyên chuỗi `data`, bằng `key2` |
| ZaloPay | agreement/bind | `app_id\|app_trans_id\|binding_data\|binding_type\|identifier\|max_amount\|req_date` |
| ZaloPay | agreement/query | `app_id\|app_trans_id\|req_date` |
| ZaloPay | agreement/pay | `app_id\|identifier\|zp_trans_token\|pay_token\|req_date` |
| ZaloPay | agreement/unbind | `app_id\|identifier\|binding_id\|req_date` |
| payOS | create | `amount, cancelUrl, description, orderCode, returnUrl` |
| SePay | form | `order_amount, merchant, currency, operation, order_description, order_invoice_number, success_url, error_url, cancel_url`, nối `key=value` bằng dấu phẩy |

**payOS.** Webhook báo số tiền của *một lần chuyển khoản*, không phải tổng (`Result.SingleTransfer`). Nếu bằng đúng số yêu cầu thì cộng ngay; nếu khác, tổng `amountPaid` được hỏi lại qua API rồi mới quyết toán, không hỏi được thì trả 500 và giữ nguyên giao dịch. Link đã huỷ hoặc hết hạn mà `amountPaid > 0` vẫn được coi là có tiền vào. Webhook của mã không tồn tại trả 200, vì payOS gọi thử bằng đơn mẫu khi lưu URL. Địa chỉ API cố định trong mã nguồn nên merchant không trỏ sang nơi khác được.

**VNPay.** Số tiền nhân 100. Thành công khi cả `ResponseCode` lẫn `TransactionStatus` bằng `00`; thất bại khi `TransactionStatus = 02`; mã mâu thuẫn, `01`, `04`, `07` thì để chờ; mã hoàn tiền (`05`, `06`, `09`) hoặc mã lạ khi truy vấn là lỗi, giữ nguyên giao dịch. Chữ ký phản hồi truy vấn được kiểm tra trước khi dùng, trừ mã `91` (không có giao dịch) vì không kết luận gì về tiền. IPN luôn trả HTTP 200 với `RspCode`: `00` nhận, `02` đã xử lý, `01` không có giao dịch, `04` lệch tiền, `97` sai chữ ký, `99` lỗi khác. `pay_url`, `api_url` chỉ nhận HTTPS thuộc `vnpay.vn` hoặc `vnpayment.vn`; địa chỉ sandbox bị từ chối khi `APP_ENV=production`, kể cả với kênh đã lưu trước đó.

**MoMo.** `resultCode` `0` là thành công; `1000`, `7000`, `7002` là đang chờ; `1001`–`1007` là thất bại. Mã khác, gồm `9000` (giữ tiền, chưa thu): IPN để chờ, truy vấn báo lỗi, giao dịch giữ nguyên. Khi truy vấn, `42` là không có giao dịch, và tổng hoàn lớn hơn phần hệ thống biết thì báo `ErrReversed`. IPN trả 204; `500` khi lỗi tạm thời, `401` sai chữ ký, `400` nội dung hỏng, `404` không có giao dịch. Phản hồi tạo và truy vấn không được kiểm chữ ký, nên `endpoint` chỉ nhận đúng hai địa chỉ của MoMo qua HTTPS; địa chỉ thử bị từ chối khi `APP_ENV=production`. Thời gian chờ gọi cổng là 35 giây vì MoMo yêu cầu ít nhất 30 giây.

**ZaloPay.** Callback chỉ có khi đã thu tiền; `type` không nằm trong phần được ký nên `data` phải có đúng `app_id`, số tiền và `zp_trans_id`. Truy vấn: `return_code` `1` là thành công, `3` là đang chờ. `return_code = 2` gồm cả lỗi của chính lệnh truy vấn (sai chữ ký, quá tải, bảo trì), nên phải xét `sub_return_code`: `-54` hết hạn là thất bại; `-101` là không có đơn; `-63`, `-217`, `-332`, `-333`, `-133x`, `-134x` là một lần trả không thành nên để chờ; mã khác báo lỗi và giữ nguyên giao dịch. Trả lời callback luôn HTTP 200 với `return_code`: `1` đã nhận, `0` xin gọi lại, `2` không hợp lệ. Phản hồi tạo và truy vấn không có chữ ký, nên `endpoint` chỉ nhận hai địa chỉ của ZaloPay. `app_user` là giá trị cố định, không gửi mã tài khoản của khách.

**Ví MoMo đã liên kết.** `partnerClientId` là mã thẻ trong app, không phải mã khách. Liên kết với số tiền 0. IPN chỉ báo có thay đổi; kết quả lấy từ `cbQuery`, rồi `bind` đổi `callbackToken` (sống 10 phút) lấy `aesToken`. `aesToken` giải bằng AES-CBC, khoá là Secret Key, IV toàn số 0; số ví đầy đủ có trong đó không được lưu. Khi trừ hoặc gỡ, token được mã hoá RSA bằng Public Key của MoMo. `2001`, `2012` là liên kết không còn (`unlinked`, dừng lịch ngay); `8000`, `8200` là MoMo đòi khách tự xác nhận (`authentication_required`, dừng lịch); `1001`, `1002`, `1004`, `1007`, `2007`, `4001` là ví không trả được (`cannot_pay`, mai thử lại); `11`–`13`, `20`–`22` là yêu cầu không được nhận; mã khác, gồm `40` và `41` (trùng mã), là chưa rõ nên để chờ rồi tra. Trừ được thì vẫn chốt bằng lệnh tra giao dịch.

**Ví ZaloPay đã liên kết.** `identifier` là mã thẻ trong app, không phải mã khách. Callback `type = 2` chỉ báo có thay đổi; kết quả lấy từ `agreement/query`. Trừ tiền gồm hai bước: tạo đơn như thường, rồi `agreement/pay`. Lỗi ở bước đầu là chắc chắn chưa trừ. Ở bước hai, `-401`, `-402`, `-1801` là chưa trừ; `-101`, `-1002`, `-1007`, `-1011` là liên kết không còn (`unlinked`, dừng lịch ngay); `-1009`, `-1010`, `-1013`, `-1019`, `-1800` là ví không trả được (`cannot_pay`, mai thử lại); `-500` và mã lạ là chưa rõ nên để chờ rồi tra đơn. Câu trả lời không có số tiền, nên khoản thu luôn được chốt bằng lệnh tra đơn.

**SePay.** Máy chủ gửi form thay trình duyệt và lấy trang thanh toán từ `Location` của câu trả lời 302, nên sai khoá bị phát hiện trước khi khách thấy. Chỉ nhận `Location` ở đúng địa chỉ của SePay và có đúng `merchant`, `order_invoice_number`, `order_amount`. IPN không ký nội dung (`Result.Unsigned`): khoá đúng chỉ cho biết phải hỏi lại đơn nào, còn kết quả và số tiền lấy từ `GET /v1/order/detail`; không hỏi được thì trả 500 để SePay gửi lại. Số đã thu là tổng các giao dịch `PAYMENT` `APPROVED`, không phải `order_amount`. Đơn chưa có ở SePay cho tới khi khách chọn cách trả, nên 404 là `not_found` chứ không phải thất bại. Huỷ giao dịch thẻ (`voidTransaction`) là cách hoàn duy nhất; đơn được đọc trước để chắc đó là khoản thẻ còn huỷ được. SePay không gắn mã của app vào lần huỷ, nhưng mỗi đơn chỉ huỷ được một lần và luôn trọn số tiền (`SeenRefund.Whole`), nên IPN `TRANSACTION_VOID` tới trước câu trả lời vẫn khớp vào đúng lần hoàn đang chờ.

**PayPal.** Cổng đầu tiên thu hai bước (`gateway.Capturer`): khách đồng ý thì đơn thành `APPROVED`, rồi app gọi `capture`. Lệnh thu chỉ chạy khi giao dịch và thanh toán còn `pending`, và chỉ từ webhook, trang quay về hoặc bộ quét, không từ nút xem kết quả. `PayPal-Request-Id` cố định theo `ref` và `invoice_id` không lặp được, nên gọi lại không thu thêm. `INSTRUMENT_DECLINED` và `PAYER_ACTION_REQUIRED` là lần trả hỏng; lỗi 422 khác khi thu thì để chờ rồi hỏi lại.

Chữ ký webhook chỉ bao CRC32 của nội dung. CRC32 dài 32 bit và tính ngược được, nên ai có một webhook thật là sửa được nội dung mà chữ ký vẫn đúng; bài thử `TestOfficialSignature` làm đúng việc đó với mẫu trong tài liệu PayPal. Vì vậy webhook chỉ dùng để biết phải hỏi lại khoản nào (`Result.Unsigned`). Chứng thư luôn được tải từ địa chỉ API của kênh, không theo tên miền trong `PAYPAL-CERT-URL`, để header không điều khiển được máy chủ gọi đi đâu.

PayPal không liệt kê lần hoàn theo khoản thu, nên app đọc đơn: `captures/{id}` cho mã đơn, đơn cho các lần hoàn. Khiếu nại đọc theo `disputed_transaction_id`; thua thì số tiền mất là `amount_refunded`. Khiếu nại ở giai đoạn `INQUIRY` chưa chặn hoàn tiền.

**Stripe.** Dùng Checkout Sessions, cố định `Stripe-Version`, `Idempotency-Key = ref`, tắt Adaptive Pricing. Chỉ `payment_status = paid` là đã có tiền; `complete` mà `unpaid` là phương thức trả chậm nên để chờ `async_payment_succeeded` hoặc `async_payment_failed`; phiên `expired` là thất bại. Sự kiện khác, phiên thu định kỳ hoặc không có `client_reference_id` được bỏ qua với HTTP 200, vì tài khoản có thể dùng chung và mã ngoài 2xx khiến Stripe gửi lại tới ba ngày. `livemode` phải khớp loại khoá. `webhook_secret` không bắt buộc lúc tạo kênh vì Stripe chỉ cấp sau khi có URL, nhưng thiếu nó thì không tạo được giao dịch. Truy vấn bằng mã phiên đã lưu ở `provider_order_id`. Phiên đã hoàn vẫn là `paid`; hoàn tiền và khiếu nại đọc riêng, xem [mục 11](#11-thanh-toán-không-qua-ví).

**Mức độ kiểm chứng.** Mạng của phiên soạn thảo chặn trang tài liệu của các cổng, nên nguồn đối chiếu là SDK:

| Nội dung | Nguồn |
|---|---|
| Chữ ký payOS, các trạng thái link, URL API | SDK Go chính thức `payos-lib-golang/v2` v2.0.2, gồm 26 mẫu webhook |
| URL, trường, chữ ký, giới hạn 9 ký tự nội dung chuyển khoản, trạng thái `PENDING/PROCESSING/PAID/CANCELLED`, webhook cần trả 2XX của payOS | Tài liệu chính thức `payos.vn/docs`, gồm một webhook mẫu có chữ ký |
| payOS: ý nghĩa `UNDERPAID/EXPIRED/FAILED`, mã lỗi khi đơn không tồn tại, có gửi lại webhook khi lỗi hay không | **Tài liệu không nêu.** Mã lạ được coi là lỗi và giữ nguyên giao dịch; mất webhook đã có bộ quét bù |
| Chữ ký MoMo create, query, IPN | `momo-payment` 0.2.2 (npm, bên thứ ba); create và IPN khớp thêm mã mẫu của `momo-wallet` |
| ZaloPay: trường, chữ ký, mã trạng thái, URL sandbox và production | Tài liệu chính thức `docs.zalopay.vn`, gồm một callback mẫu có chữ ký; sandbox trả đúng dạng phản hồi `-402` khi sai khoá |
| ZaloPay: `return_code = 0` để xin gọi lại, tối đa 3 lần | Mã mẫu trong tài liệu chính thức; trang đặc tả chỉ nêu `1` và `2` |
| ZaloPay: tạo đơn và thanh toán trọn vẹn; `amount` khi khách có khuyến mãi | **Chưa kiểm chứng.** Khoá demo công khai không còn dùng được. Lệch tiền thì giao dịch chuyển sang chờ duyệt |
| ZaloPay: liên kết ví, trừ tiền và gỡ liên kết | Tài liệu chính thức, gồm một callback mẫu; sandbox có đủ năm đường dẫn `agreement/*`. Liên kết và trừ tiền trọn vẹn **chưa kiểm chứng**, cần hợp đồng Auto Debit |
| SePay: trường, chữ ký, trạng thái, API tra đơn và huỷ giao dịch | Tài liệu chính thức `developer.sepay.vn`; câu trả lời 302 và trang thanh toán đã thấy thật qua bản thử công khai của SePay |
| SePay: thanh toán trọn vẹn, IPN, hình dạng lỗi khi huỷ không được, trạng thái đơn sau khi huỷ | **Chưa kiểm chứng**, cần tài khoản thử. Mã lạ thì giữ nguyên giao dịch |
| PayPal: trường, trạng thái, mã lỗi, sự kiện, khiếu nại | Mô tả OpenAPI và tài liệu chính thức `developer.paypal.com`; sandbox trả đúng dạng lỗi khi sai khoá |
| PayPal: chữ ký webhook | Mẫu có chữ ký trong tài liệu chính thức và chứng thư tải từ sandbox. Nội dung mẫu bị che một phần nên CRC32 được tìm lại từ chữ ký |
| PayPal: trả tiền, thu, hoàn trọn vẹn; tiền bị rút vì thua khiếu nại có hiện thêm thành một lần hoàn trong đơn hay không | **Chưa kiểm chứng**, cần tài khoản thử. Nếu có thì credit phải thu lại bị tính nhiều hơn thực tế với khiếu nại một phần |
| VNPay: chữ ký, tham số, bảng mã, `RspCode`, URL sandbox | Hai trang tài liệu chính thức "thanh-toan-pay" và "truy-van-hoan-tien" (bản in 25/12/2026); test so chữ ký với kết quả của `vnpay` 2.5.2 (npm) |
| VNPay: IPN dừng khi nhận `00` hoặc `02`, mã khác hoặc quá thời gian chờ thì gửi lại mỗi 5 phút, tối đa 10 lần | Tài liệu chính thức |
| VNPay: URL production | **Tài liệu không nêu.** Dùng URL VNPAY cấp khi nghiệm thu |
| VNPay: tham số rỗng trong chữ ký IPN | Mã mẫu PHP chính thức ký cả tham số rỗng, gói `vnpay` thì bỏ. App nhận cả hai cách |
| MoMo: `resultCode` 0, 1000, 1001, 1005, 1006, 7000, 7002, 42; IPN trả 204 trong 15 giây; chờ tối thiểu 30 giây | Trích đoạn tài liệu chính thức qua công cụ tìm kiếm, chưa đọc nguyên trang |
| MoMo: `resultCode` 1002, 1003, 1004, 1007; URL production; `orderExpireTime` tính bằng phút; `refundTrans` | SDK bên thứ ba (`@longdoo/node-payment-gateway`, `@nodepay/momo`, `pay-sandbox`) |
| MoMo, liên kết ví: đường dẫn, trường, chuỗi ký, cách giải `aesToken`, mã kết quả | Nội dung tài liệu chính thức (`wallet/pay-with-token`, `atm/pay-with-token`) lấy qua công cụ tìm kiếm, chưa đọc nguyên trang. Chuỗi ký của `pay` và `delete` ghi ở trang thẻ ATM dùng chung đường dẫn |
| MoMo, liên kết ví: kiểu đệm RSA (đang dùng PKCS#1 v1.5), `orderId` khi gỡ (đang dùng mã mới), `userInfo` có bắt buộc không | **Suy đoán.** Sai thì MoMo từ chối yêu cầu, không gây trừ tiền nhầm |
| MoMo: mức tiền tối đa, cách MoMo gửi lại IPN, phản hồi thật của API | **Chưa kiểm chứng.** Các nguồn ghi mức tối đa khác nhau; API thử trả 403 từ môi trường soạn thảo |
| Stripe: trường, trạng thái, sự kiện, chữ ký, VND không có phần lẻ | Tài liệu chính thức `docs.stripe.com`; test so chữ ký với header do SDK chính thức `stripe` 23.4.0 (npm) tạo; `api.stripe.com` trả đúng dạng lỗi khi sai khoá |
| Stripe: lưu thẻ bằng phiên `setup`, trừ `off_session`, mã từ chối, 5xx là chưa rõ kết quả | Tài liệu chính thức `docs.stripe.com` |
| Stripe: tạo phiên, thanh toán, lưu thẻ và trừ thẻ trọn vẹn; quyền tối thiểu của khoá `rk_`; tài khoản nào nhận được VND | **Chưa kiểm chứng.** Cần tài khoản Stripe |

## 3. Mô hình dữ liệu

```mermaid
erDiagram
  merchants ||--o{ channels : ""
  merchants ||--o{ api_keys : ""
  merchants ||--o{ merchant_users : ""
  admin_users ||--o{ merchant_users : ""
  channels ||--o{ transactions : ""
  channels ||--o{ recon_runs : ""
  channels ||--o{ webhook_events : ""
  transactions ||--o{ transaction_events : ""
  transactions ||--o{ outbox : ""
  recon_runs ||--o{ recon_items : ""
```

| Bảng | Cột chính | Ràng buộc quan trọng |
|---|---|---|
| `merchants` | code, name, enabled, webhook_url, webhook_secret (bản mã) | `code` unique |
| `channels` | uid, code, provider, name, currency, enabled, min/max_amount, settings (jsonb), secrets (jsonb bản mã) | `uid` ngẫu nhiên, unique, không đổi; unique `(merchant_id, code)` |
| `transactions` | ref, api_key_id, request_id, channel_id, account_ref, amount, paid_amount, currency, status, provider_order_id, provider_txn_id, pay_url, qr_data, return_url, last_checked_at, expires_at, paid_at | unique `ref`; unique `(merchant_id, request_id)`; `amount > 0` |
| `transaction_events` | transaction_id, từ/đến trạng thái, nguồn, người thực hiện, ghi chú | chỉ thêm |
| `cards` | account_ref, customer_id, method_id, brand, last4, hạn thẻ, trạng thái | không có số thẻ |
| `autopays` | card_id, amount, every, next_run_at, seq, running, failures | unique `(merchant_id, request_id)` |
| `webhook_events` | channel_id, transaction_id, payload, hợp lệ, kết quả | payload của request sai chữ ký bị cắt ngắn |
| `outbox` | merchant_id, transaction_id, event_id, type, payload, attempts, next_attempt_at, delivered_at | index theo `next_attempt_at` |
| `recon_runs` | channel_id, nguồn, từ/đến, trạng thái, số khớp/lệch, tổng tiền | unique `(channel_id, từ, đến)` cho lần chạy tự động |
| `recon_items` | run_id, transaction_id, loại, giá trị hai phía, đã xử lý, ghi chú | chỉ lưu dòng chênh lệch |
| `api_keys` | name, key_hash (SHA-256), revoked_at | key chỉ hiện một lần lúc tạo |
| `admin_users` | email, mật khẩu băm (bcrypt), is_platform_admin | |
| `merchant_users` | merchant_id, user_id, vai trò | unique `(merchant_id, user_id)` |
| `passkeys` | user_id, rp_id, credential_id, public_key, sign_count, name | `rp_id` là tên miền lúc thêm; đổi `ADMIN_URL` thì passkey cũ không tính và mã 6 số dùng lại được |
| `admin_sessions` | token_hash (SHA-256), user_id, expires_at | bị xoá khi khoá tài khoản hoặc đổi mật khẩu |
| `audit_logs` | hành động, đối tượng, trường đã đổi | chỉ thêm |

**Cách ly merchant.** Mọi bảng nghiệp vụ có `merchant_id`. Khoá ngoại là khoá kép `(merchant_id, id)`, nên database từ chối giao dịch của merchant A trỏ tới kênh của merchant B kể cả khi code sai. Mọi hàm truy vấn cho API bắt buộc nhận `merchant_id`, lấy từ API key chứ không từ dữ liệu người gọi.

`ref` là 15 chữ số: `yymmdd` theo giờ Việt Nam + 9 số ngẫu nhiên. Dạng này vừa với `orderCode` kiểu số của payOS, tiền tố ngày của ZaloPay, và không bị Excel làm tròn. Trùng mã thì sinh lại.

## 4. Luồng chính

### 4.1 Thanh toán

```mermaid
sequenceDiagram
  participant S as Hệ thống của bạn
  participant P as PaymentGateway
  participant G as Cổng
  S->>P: POST /api/v1/payments (flow direct)
  P->>P: Lưu giao dịch pending
  P->>G: CreatePayment
  G-->>P: pay_url / QR
  P-->>S: id, next_action
  Note over S,G: Khách thanh toán trên trang của cổng
  G->>P: Webhook có chữ ký
  P->>P: Quyết toán (4.2)
  P-->>G: Phản hồi theo chuẩn cổng
  P->>S: Webhook kết quả (outbox)
```

Giao dịch được lưu **trước** khi gọi cổng, nên webhook đến sớm hay lỗi giữa chừng vẫn có bản ghi để khớp. Khi khách quay về `/return/{ref}`, dịch vụ hỏi lại cổng rồi chuyển hướng về `return_url`; tham số trên URL quay về không được dùng để ghi đã trả.

### 4.2 Quyết toán – đường duy nhất ghi đã trả

Webhook, bộ quét, nút Đồng bộ đều gọi chung một hàm, chạy trong một giao dịch database:

1. `SELECT … FOR UPDATE` giao dịch theo `(channel_id, ref)`. Điều kiện kênh ngăn dùng key của kênh này xác nhận giao dịch của kênh khác.
2. Đã `paid`: dừng, trả "trùng".
3. Kết quả không phải `paid`: cập nhật trạng thái nếu hợp lệ, dừng.
4. Sai số tiền hoặc tiền tệ: chuyển `review`, dừng.
5. Cập nhật `paid` cho giao dịch và thanh toán, thêm `transaction_events`, `outbox`.
6. Commit rồi mới phản hồi cổng.

Khoá dòng xử lý trường hợp đồng thời. Admin duyệt giao dịch `review` cũng đi qua bước 5, với số tiền thực nhận.

```mermaid
stateDiagram-v2
  [*] --> pending
  pending --> paid
  pending --> failed
  pending --> expired
  pending --> review: lệch tiền
  failed --> paid: cổng xác nhận muộn
  expired --> paid: cổng xác nhận muộn
  failed --> review: lệch tiền
  expired --> review: lệch tiền
  review --> paid: Admin duyệt
  review --> failed: Admin từ chối (chốt hẳn)
  paid --> [*]
```

### 4.3 Tác vụ nền

| Tác vụ | Chu kỳ | Cách chạy |
|---|---|---|
| Quét giao dịch `pending` | 30 giây | Lấy giao dịch tạo trên 2 phút, mỗi giao dịch hỏi lại tối đa 5 phút/lần |
| Chuyển hết hạn | Cùng bộ quét | Chỉ khi quá hạn 15 phút **và** cổng trả lời là chưa thanh toán; nếu cổng luôn lỗi thì chờ 24 giờ |
| Gửi webhook về hệ thống | 5 giây | Giãn cách tăng dần, tối đa 10 lần, sau đó báo đỏ trên giao diện |
| Trừ thẻ theo lịch | 5 giây | Nhận lượt tới hạn, trừ thẻ, theo dõi lượt đang chạy (4.4); gỡ ở phía cổng các thẻ đã xoá |
| Đối soát API | 01:00 giờ Việt Nam | Mỗi kênh có giao dịch hôm trước, kể cả kênh đã tắt; lỗi thì thử lại, tối đa 3 lượt |

Các tác vụ nhận việc bằng `FOR UPDATE SKIP LOCKED`, nên chạy nhiều bản không bị trùng.

### 4.4 Trừ thẻ theo lịch

Cổng nào lưu được thẻ thì cài thêm interface `gateway.CardVault` (`SetupCard`, `CardResult`, `ChargeCard`, `RemoveCard`); hiện là Stripe và Mock.

1. Nhận lượt: tăng `seq` và đặt `running` trong một câu lệnh, **trước** khi gọi cổng.
2. Tạo thanh toán với `request_id = autopay:<uid>:<seq>`. Unique `(merchant_id, request_id)` bảo đảm chạy lại hay chạy song song chỉ tạo một thanh toán. Tiền tố này bị cấm với API.
3. `ChargeCard` trả kết quả ngay và đi qua hàm quyết toán ở 4.2. Lỗi `Rejection` là chắc chắn chưa trừ. Lỗi khác (mất mạng, HTTP 5xx) là **chưa rõ**: giao dịch giữ `pending`, bộ quét tra lại, và quy tắc không bắt đầu lượt mới.
4. Giao dịch có kết quả thì đóng lượt và đặt `next_run_at`.

Với Stripe, lượt chưa rõ được tra bằng danh sách PaymentIntent của Customer rồi khớp `metadata.ref`, không gửi lại lệnh trừ tiền. Mỗi thẻ có một Customer riêng. Webhook của phiên `setup` chỉ báo có thay đổi; dữ liệu thẻ luôn lấy từ API.

Nếu cổng không trả lời suốt 24 giờ thì giao dịch chuyển `expired` và lượt tính là lỗi. Trường hợp hiếm này có thể dẫn tới hai lần trừ; cả hai đều được báo cho merchant.

## 5. API

Xác thực: `Authorization: Bearer <api_key>`. Số tiền luôn là số nguyên theo đơn vị nhỏ nhất (VND: đồng, USD: cent).

| Phương thức | Đường dẫn | Mục đích |
|---|---|---|
| POST | `/api/v1/payments` | Tạo thanh toán |
| GET | `/api/v1/payments/{id}` | Xem một thanh toán |
| GET | `/api/v1/transactions` | Danh sách, lọc, phân trang bằng cursor |
| GET | `/api/v1/channels` | Các kênh đang bật (không có cấu hình) |
| POST, GET | `/api/v1/cards` | Tạo trang lưu thẻ; danh sách thẻ của một tài khoản |
| GET, DELETE | `/api/v1/cards/{id}` | Xem, gỡ thẻ |
| POST, GET | `/api/v1/autopays` | Tạo, liệt kê lịch trừ thẻ |
| GET | `/api/v1/autopays/{id}` | Xem một lịch |
| POST | `/api/v1/autopays/{id}/{pause,resume,cancel}` | Dừng, chạy tiếp, huỷ |
| GET, POST | `/webhooks/{channel_uid}` | Cổng gọi vào |
| GET | `/return/{ref}` | Khách quay về |
| GET, POST | `/l/{id}` | Trang link thanh toán |
| GET | `/healthz`, `/readyz` | Tiến trình còn sống; sẵn sàng nhận khách (có database) |

Nội dung từng yêu cầu và phản hồi nằm trong [openapi.json](api/openapi.json); cách dùng ở [INTEGRATION.md](INTEGRATION.md).

Lỗi có dạng `{"error":{"code":"amount_out_of_range","message":"…"}}`: 400 sai dữ liệu, 401 sai key, 404 không có, 409 trùng `request_id` khác nội dung, 502 cổng lỗi.

**Webhook gửi đi** mang header `X-Signature: t=<unix>,v1=<HMAC-SHA256(t + "." + body)>` và `X-Event-Id`. Có thể gửi lặp, nên phía nhận cần bỏ qua `X-Event-Id` đã xử lý. Mỗi tin được gửi tối đa 10 lần với khoảng chờ tăng dần từ 30 giây đến 6 giờ (tổng khoảng 11 giờ), rồi chờ người bấm gửi lại. Tiền về lệch thì gửi `payment.review` ngay, rồi `payment.paid` hoặc `payment.failed` khi có người duyệt.

## 6. Bảo mật

**Mã hoá key**

- Mỗi merchant có một cặp khoá riêng; bí mật được niêm phong bằng khoá công khai (HPKE: X25519, HKDF-SHA256, AES-256-GCM). Khoá bí mật nằm trong `merchant_keys`, được bọc bằng `MASTER_KEYS` hoặc KMS. Chi tiết ở mục 15.
- Bản mã gắn với merchant, kênh và tên trường; chép sang chỗ khác sẽ mở không được. Dữ liệu cũ dạng `v1:<key_id>:<base64>` vẫn đọc được và được đổi khi chạy `rotate-keys`.
- `MASTER_KEYS="k2:<base64>,k1:<base64>"`: khoá đầu để bọc, các khoá sau chỉ để mở.
- Đổi khoá: thêm khoá mới lên đầu, khởi động lại, chạy `server rotate-keys`, rồi bỏ khoá cũ.
- **Mất khoá chính là mất toàn bộ key đã lưu**; phải sao lưu khoá tách biệt với bản sao lưu database.

| Rủi ro | Biện pháp |
|---|---|
| Giả webhook | Kiểm tra chữ ký, khớp kênh, khớp số tiền |
| Phát lại webhook | Quyết toán idempotent |
| Lộ key qua log | Kiểu dữ liệu bí mật tự che khi in; không log cấu hình |
| Chiếm phiên quản trị | Cookie `HttpOnly`, `Secure`, `SameSite`; chống CSRF; giới hạn số lần đăng nhập |
| Quên điều kiện `merchant_id` trong câu truy vấn | Row-Level Security trong PostgreSQL, mục 15 |
| SSRF qua `webhook_url` và URL API trong cấu hình kênh | Chỉ HTTPS, chặn IP nội bộ lúc kết nối, không theo redirect |
| Cổng Mock lọt vào production | Chỉ đăng ký khi `ENABLE_MOCK=true`; từ chối khởi động nếu `APP_ENV=production` |
| CSV chứa công thức | Vô hiệu hoá ô bắt đầu bằng `= + - @` khi xuất |

## 7. Đối soát

**Qua API**: lấy giao dịch có `coalesce(paid_at, created_at)` trong kỳ, gọi `Query` với tối đa 5 luồng, phân loại. Query lỗi được ghi là "không kiểm tra được", không tính là khớp.

**Qua file**: tự nhận dấu phân cách và BOM; đoán cột theo tên, người dùng chỉnh lại được. Khớp theo `ref` trước, sau đó `provider_txn_id`. Bỏ tiền tố `yymmdd_` của ZaloPay. Số tiền phân tích theo tiền tệ (`100.000`, `100,000` đều là 100000 VND); dòng mơ hồ báo lỗi thay vì đoán. Cuối cùng, giao dịch `paid` trong kỳ mà file không có được ghi là thiếu phía cổng.

Dòng không đọc được vẫn được liệt kê là "không đọc được dòng", không bị bỏ qua im lặng. Nhiều dòng của cùng một đơn chỉ tính là trùng khi có từ hai dòng **thành công** trở lên. Sau khi hỏi cổng, giao dịch được đọc lại từ database trước khi so sánh, để khoản vừa được cộng không bị báo lệch nhầm.

Mỗi lượt chạy ở nền, có trạng thái `draft / running / done / failed`. Mỗi kênh chỉ chạy một lượt cùng lúc (ràng buộc unique). Lượt đang chạy ghi nhịp tim; quá 5 phút không có nhịp thì bị đánh dấu lỗi.

## 8. Cấu hình triển khai

| Biến | Ý nghĩa |
|---|---|
| `DATABASE_URL` | Kết nối PostgreSQL |
| `MASTER_KEYS`, hoặc `KMS_URL` cùng `KMS_TOKEN(_FILE)` | Khoá mã hoá chính |
| `MASTER_PUBLIC_KEY`, `ADMIN_KEYS` | Thay cho `MASTER_KEYS` ở `ROLE=admin` |
| `ADMIN_URL` | Tên miền riêng của trang quản trị |
| `METRICS_TOKEN` | Mở `/metrics` |
| `PUBLIC_URL` | URL công khai, dùng tạo webhook và return URL |
| `LISTEN_ADDR`, `APP_ENV`, `ENABLE_MOCK` | Vận hành |
| `RECON_DAILY_AT` | Giờ đối soát tự động, mặc định `01:00`; `off` là tắt |
| `ROLE`, `REPLICAS`, `RATE_PER_*` | Chạy nhiều bản, xem mục 12 |

Đi kèm Dockerfile, `compose.yaml` cho dev và log JSON.

## 9. Kiểm thử

- **Đơn vị**: vector chữ ký từng cổng, ánh xạ mã trạng thái, mã hoá và đổi khoá, phân tích số tiền, đọc CSV.
- **Tích hợp với PostgreSQL thật**: webhook đồng thời, trùng `request_id`, lệch tiền, sai kênh, hết hạn rồi trả muộn.
- **Adapter**: server giả lập cổng qua HTTP.
- **Đầu cuối**: cổng Mock, từ tạo thanh toán đến webhook và đối soát.
- **Sandbox thật**: cần tài khoản merchant và mở mạng tới các cổng.

## 10. Kế hoạch triển khai

| Giai đoạn | Nội dung | Xong khi |
|---|---|---|
| M1 Lõi | Schema nhiều merchant, mã hoá, registry, quyết toán, bộ quét, Mock, API, lệnh quản trị | Tiêu chí nghiệm thu 1–5 và 7 đạt với Mock |
| M2 Cổng | VNPay, MoMo, ZaloPay, payOS, Stripe | Test chữ ký và adapter đạt |
| M3 Quản trị | Đăng nhập, merchant và phân quyền, cấu hình kênh, giao dịch, duyệt lệch tiền, API key, nhật ký | Cấu hình được một kênh hoàn toàn qua giao diện |
| M4 Đối soát | API, file CSV, chạy hằng ngày | Tiêu chí 6 đạt |
| M5 Sẵn sàng chạy | Webhook gửi đi, Docker, tài liệu vận hành, sandbox | Tiêu chí 8 đạt |

## 11. Thanh toán không qua ví

**Dữ liệu.** `payments` là khoản cần thu của merchant; mỗi lần khách bấm một cổng là một dòng `transactions` có `payment_id`. Nhờ vậy năm adapter, webhook, bộ quét và đối soát giữ nguyên. `settle()` vẫn là đường duy nhất ghi nhận tiền; giao dịch có `payment_id` thì cập nhật thanh toán thay vì cộng ví.

| Tình huống | Xử lý |
|---|---|
| Khách trả hai lần qua hai cổng | Khoản đầu quyết định; khoản sau cộng vào `duplicate_amount`, báo `payment.duplicate` và hiện cảnh báo tới khi có người xác nhận đã hoàn |
| Hết hạn rồi tiền mới về | Chuyển sang `paid` và báo `payment.paid` |
| Lệch tiền | `review`, chờ người duyệt; credit tính lại trên số thực nhận theo quy tắc đã khoá |
| Gửi lại yêu cầu tạo | So `request_hash`: giống thì trả bản cũ, khác thì từ chối |

**Credit.** `credit_rules` chỉ thêm dòng, không sửa. Thanh toán giữ số credit, đơn vị và mã quy tắc lúc tạo.

**API key.** Bản ghi có `scopes`, `allowed_ips`, `daily_limits`, `expires_at`. Key ký được lưu dạng mã hoá vì phải dùng lại để tính HMAC; key gửi thẳng chỉ lưu dạng băm. Nonce đã dùng nằm ở `api_nonces`, có ràng buộc duy nhất nên một yêu cầu bị chép lại chỉ qua được một lần, kể cả khi tới nhiều bản cùng lúc. Hạn mức trừ thẻ khoá dòng key rồi mới cộng, nên gọi đồng thời không vượt được.

**Trang `/pay/{id}`.** Mã ngẫu nhiên 128 bit, CSP không cho script, không cho nhúng iframe trừ khi merchant bật (mục 12). Chọn cổng là POST có kiểm tra cùng nguồn.

**Đăng nhập.** Phiên chỉ dùng được khi `confirmed_at` khác null, tức là đã nhập mã hai bước. Nhập mã xong thì đổi token phiên. `totp_last_step` chặn dùng lại mã. Thao tác nhạy cảm bọc bởi `sensitive()`, so tuổi của `confirmed_at`.

**Passkey.** `internal/webauthn` tự kiểm tra chữ ký, không dùng thư viện ngoài: đúng loại lượt, đúng câu đố, đúng `origin` của `ADMIN_URL`, đúng băm tên miền, có người chạm và đã kiểm tra vân tay hay mã máy, số đếm phải tăng nếu thiết bị có đếm. Câu đố nằm ở `admin_sessions.challenge`, lấy ra là xoá nên sai hay đúng cũng chỉ thử được một lần. Không kiểm tra chứng thực của hãng thiết bị vì người thêm khoá đã đăng nhập xong. Passkey vẫn đi sau mật khẩu. Tài khoản có passkey thì `useCode` từ chối mã 6 số, nếu không trang giả chỉ việc xin mã 6 số thay cho passkey; mã dự phòng vẫn nhận và luôn báo qua email, đây là lối vào duy nhất trang giả còn xin được. Chỉ hai trang có passkey được chạy script (`script-src 'self'`).

**Email.** `audit.Write` ghi thư vào bảng `mails` trong cùng transaction với thay đổi, nên không có thay đổi nào lọt mà không báo. Thư quá 24 giờ chưa gửi được thì bỏ.

**Hợp đồng.** Test so `docs/api/openapi.json` với route, quyền và các trường JSON trong code. `internal/conformance` đóng vai core giả; test của nó chạy một ứng dụng mẫu đúng và 14 ứng dụng cố tình sai để chắc rằng mỗi lỗi đều bị bắt.

## 12. Nhiều bản và nhiều cách tích hợp

**Tách vai trò.** `ROLE` chọn route và tác vụ nền nào được bật; code và image giống nhau. Các tiến trình không nói chuyện với nhau, chỉ gặp nhau ở PostgreSQL: hàng đợi nhận việc bằng `SKIP LOCKED`, migration và đối soát có khoá riêng.

**Trạng thái dùng chung.** Lần sai mật khẩu và sai mã nằm ở `login_failures`. Mỗi lần thử được ghi trước khi kiểm tra, dưới khoá theo tài khoản, nên gửi dồn tới nhiều bản cũng không vượt được 10 lần. Giới hạn tốc độ vẫn nằm trong bộ nhớ để không thêm một lượt ghi cho mỗi yêu cầu; mỗi bản giữ `1/REPLICAS`.

**Kiểu thanh toán.** `payments.flow` là `hosted` hoặc `direct`. `direct` tạo lần thử ngay lúc tạo thanh toán, dùng chung đường với trừ thẻ đã lưu: một lần thử, hỏng hay hết hạn là thanh toán kết thúc. `request_id` của lần thử cố định nên gửi lại không tạo thêm giao dịch ở cổng.

**Link.** `payment_links` chỉ là khuôn; mỗi lần mở sinh một `payments` với `request_id` bắt đầu bằng `link:`, tiền tố mà API không cho dùng. Link một lần đánh số thứ tự trong `request_id`, nên nhiều người mở cùng lúc vẫn chung một thanh toán. Mở link là ghi database từ người lạ, nên giới hạn theo IP chặt hơn 10 lần so với xem trang.

**Cửa sổ bật lên.** `checkout.js` chạy trong trang của merchant nên được giữ nhỏ: mở `<dialog>` chứa iframe `?embed=popup`, không gửi tin, không nghe `postMessage`, không biết kết quả. Trang của cổng mở ở tab khác với `rel=noopener`. Khung tự hỏi lại kết quả bằng header `Refresh`, và được tải lại khi khách quay về tab cũ. Tab của cổng mang cookie `pgw_popup` (chỉ để hiển thị) để biết nên mời khách đóng tab.

**Iframe.** `frame-ancestors` lấy đúng danh sách tên miền quay về, và chỉ khi merchant bật và URL có `embed=1`. Tên miền được kiểm tra ký tự để không chèn được chỉ thị CSP khác. Form dùng `target="_top"`.

## 13. Bản private

Gói cài ở `deploy/private`: một file Compose, một kịch bản `pgw`, không cần gì ngoài Docker. Mọi việc đụng tới khoá hay dữ liệu nằm trong lệnh của dịch vụ và có test; kịch bản chỉ nối chúng lại.

**Ranh giới.** Database nằm trong mạng không ra được internet, dịch vụ dùng tài khoản không phải superuser. Khoá và mật khẩu là file trong thư mục 0700, không phải biến môi trường, nên không hiện ở `docker inspect`. Chỉ Caddy mở cổng ra ngoài.

**Thiết lập lần đầu.** `/admin/setup` chỉ mở bằng mã một lần do `server setup-link` in ra trên máy chủ, có hạn 60 phút, và chỉ khi chưa có tài khoản nào; ngoài ra trả 404. Người lạ mở trang trước cũng không giành được quyền. Database chỉ giữ hash của mã. Người cài phải nhập 8 ký tự cuối của bản sao khoá chính; đó là 48 bit trong 256 bit của khoá nên không giúp đoán phần còn lại.

**Bản sao lưu.** `pg_dump | server backup-seal`. Khoá riêng cho mỗi bản, suy ra bằng HKDF từ khoá chính và muối ngẫu nhiên. Dữ liệu chia khối 1 MiB, mỗi khối AES-256-GCM với nonce là số thứ tự kèm cờ khối cuối, nên cắt cụt, đảo thứ tự hay sửa đều bị phát hiện. File mang đuôi `.part` cho tới khi đọc lại được trọn vẹn.

**Khôi phục.** Dựng database mới bên cạnh, giải mã thử mọi key và so ví với sổ cái, đạt mới đổi tên trong một transaction; dữ liệu cũ được giữ. Database vừa khôi phục không biết những gì xảy ra sau lúc sao lưu, nên `after-restore`:

| Rủi ro | Xử lý |
|---|---|
| Lịch trừ thẻ đã chạy kỳ này rồi, chạy lại là trừ khách hai lần | Tạm dừng mọi lịch, lý do `restored`; người quản trị đối chiếu rồi mới bật |
| Phiên của người đã bị khoá sống lại | Xoá mọi phiên |
| API key, website đã ngắt, thẻ, tài khoản đã gỡ sống lại | Không tự biết được cái nào; nhắc ở trang Hệ thống cho tới khi xác nhận |
| Khoản khách đã trả mà hệ thống không có | Hướng dẫn đối soát từ ngày sao lưu |
| Lần hoàn tiền đang xếp hàng có thể đã gửi rồi | Coi như đã gửi, chỉ hỏi lại cổng |
| Lần hoàn tiền tạo sau lúc sao lưu biến mất, số còn hoàn được hiện cao hơn thực tế | Stripe: một lượt đối soát cho khoảng đó tìm lại được. Cổng khác **không tự biết hết**, hãy so với trang của cổng trước khi hoàn |

**Nâng cấp.** `.deployed.env` ghi bản đang chạy, `image.env` là bản trong gói. `upgrade` sao lưu bằng bản cũ, chạy bản mới, không lên được thì quay lại bản cũ. Nếu bản mới đã đổi cấu trúc database thì bản cũ từ chối khởi động thay vì ghi sai, và kịch bản in lệnh khôi phục.

**Phát hành.** Image nền ghim theo digest; build hai lần ra cùng digest (kiểm tra trong CI). Gói ghi digest của image, và gói được ký bằng danh tính của workflow, nên kiểm một chữ ký là đủ cho cả hai.

## 14. SDK PHP và plugin WooCommerce

SDK không phụ thuộc thư viện nào và dùng chung mẫu chữ ký `docs/api/vectors.json` với core. Khi đóng gói plugin, namespace của SDK được đổi thành `PaymentGatewayWoo\Sdk` để không đụng bản SDK khác trên cùng website.

**Một chỗ duy nhất ghi nhận đã trả.** Webhook, khách quay về, lịch hỏi lại và nút của người quản trị đều đi qua `Orders::settle()`. Hàm này chỉ nhận dữ liệu vừa hỏi từ core, chạy trong khoá MySQL (`GET_LOCK`) theo từng đơn, và đọc lại đơn từ database sau khi có khoá. Không gọi core khi đang giữ khoá, vì lúc đó core có thể đang gửi webhook cho chính đơn này.

**Không thu hai lần.** Nội dung yêu cầu được ghi vào đơn *trước* khi gọi core, và `request_id` suy ra từ đơn cùng số lần thử. Mất câu trả lời thì lần sau gửi lại đúng yêu cầu cũ và nhận lại thanh toán cũ. Chỉ mở lần mới khi lần cũ đã hỏng, hết hạn, hoặc đơn đổi số tiền.

| Rủi ro | Xử lý |
|---|---|
| Khách sửa `status=paid` trên URL quay về | URL chỉ dùng để tìm đơn (kèm khoá đơn); trạng thái hỏi từ core |
| Webhook bị chặn hoặc mất | Hỏi lại khi khách quay về, sau 10 phút, 45 phút và một ngày |
| WooCommerce tự huỷ đơn khách đang trả | Hỏi core trước khi cho huỷ |
| Lộ khoá | Không in lại ở trang cài đặt; đặt được trong `wp-config.php` thay vì database. Key mặc định không trừ được thẻ |
| Core qua HTTP thường | Từ chối, trừ localhost hoặc khi đặt `PAYMENTGATEWAY_ALLOW_HTTP` |

**Nút Kết nối.** `state` và `verifier` nằm ở transient gắn với người đang đăng nhập, nên người khác mở địa chỉ quay về cũng không nối được. Bản sao của website mang theo key thật: plugin so địa chỉ hiện tại với địa chỉ lúc kết nối, cảnh báo, và khi ngắt ở bản sao thì chỉ xoá tại chỗ.

## 15. Bản trung tâm

**Khoá riêng từng merchant (S7).** Niêm phong chỉ cần khoá công khai, mở cần khoá bí mật của merchant, mà khoá đó được bọc. Tiến trình mở xong nhớ trong 10 phút và mỗi lần mở ghi một dòng vào `key_opens`; không ghi được thì không mở. Merchant xem được các lần mở này, gộp theo ngày, ở trang Nhật ký. Lớp bọc là cặp khoá suy ra từ `MASTER_KEYS`, hoặc transit engine của Vault/OpenBao với ngữ cảnh của merchant.

**Chia quyền theo tiến trình (S8).** `ROLE=admin` chỉ có phần công khai của lớp bọc: nhập key được, đọc lại thì không. Việc cần gọi cổng thì ghi yêu cầu vào database để `worker` làm (`sync_requested_at`, đối soát `queued`). Khoá TOTP dùng `ADMIN_KEYS` riêng. Trang quản trị ở tên miền khác thì tên miền đó không phục vụ gì khác, và ngược lại.

**Ngăn cách trong database (S9).** Mọi bảng có `merchant_id` bật và ép Row-Level Security theo biến phiên `pgw.merchant`. Biến này lấy từ `context` lúc mượn kết nối: `store.Merchant(ctx, id)` cho một merchant, `store.System(ctx)` cho việc của cả hệ thống, không đặt là không thấy dòng nào. Bảng mới có `merchant_id` mà thiếu chính sách thì test hỏng. Superuser bỏ qua mọi chính sách, nên `check` báo hỏng khi chạy production bằng superuser. Biến phiên theo kết nối nên không dùng được PgBouncer chế độ transaction.

**Người vận hành (S11).** Quản trị nền tảng không có quyền ở merchant nào nếu không phải thành viên. `support_grants` do merchant cấp, tối đa 7 ngày, chỉ tới vai trò vận hành, mỗi trang mở ra đều ghi nhật ký. Khi có `SMTP_URL`, mật khẩu mới do chính chủ đặt qua link trong email nên người vận hành không biết.

**Nút Kết nối.**

| Rủi ro | Xử lý |
|---|---|
| Gửi link kết nối cho người khác bấm, để lấy key của họ | Trang ghi rõ tên miền, bắt đánh dấu "là website của tôi"; `return_url` và `webhook_url` buộc cùng tên miền với `site` |
| Nối website của nạn nhân vào tài khoản kẻ gian để nhận tiền thay | Plugin so `state` gắn với phiên của người đang bấm |
| Lộ mã trên URL | Mã sống 5 phút, dùng một lần, gắn PKCE; thử sai cũng mất mã |
| Website bị chiếm | Key không có quyền trừ thẻ; hoàn tiền tắt mặc định và có hạn mức; chỉ thấy đơn của mình |
| Người đồng ý vừa bị gỡ quyền | Kiểm tra lại lúc đổi mã |

`connections` giữ một dòng cho mỗi website. Kết nối lại thì dùng tiếp dòng cũ và thu hồi key cũ, nên đơn cũ vẫn thuộc website đó. Mỗi tin webhook được xếp hàng riêng cho địa chỉ chung của merchant và cho website sở hữu đơn, mỗi nơi một khoá ký.

**Hoàn tiền.** `refunds` được ghi trước khi gọi cổng, dưới khoá của giao dịch, nên tổng các lần hoàn không vượt số đã thu. `worker` đặt `sent_at` rồi mới gửi, và không bao giờ gửi lần hai; không rõ kết quả thì hỏi lại cổng.

**Tiền trả lại ở nơi khác** (`internal/payment/reversal.go`). Cổng cài `ReversalReader` (Stripe, PayPal, SePay) thì webhook chỉ báo "khoản này có thay đổi", chi tiết luôn được hỏi lại, nên tin sai thứ tự không gây sai. `SyncReversals` chạy từ webhook, tiến trình nền, nút ở trang giao dịch và đối soát; ghi dưới khoá dòng giao dịch, nhận ra lần hoàn theo `ref` rồi theo mã của cổng. Lần hoàn có `origin` `gateway` hoặc `manual` không bao giờ bị gửi sang cổng. Câu hỏi bắt đầu trước thì không đè được kết quả của câu hỏi sau (`disputes.seen_at`). Cổng chỉ cho thấy là đã hoàn (VNPAY, MoMo) thì trả `ErrReversed`, đối soát ghi loại `reversed` để người quản trị ghi lại bằng tay.

Kết quả lần hoàn đã chốt chỉ đổi trong hai trường hợp: `succeeded` thành `failed` khi ngân hàng trả tiền về, và `failed` thành `succeeded` khi trước đó kết luận là cổng không nhận được mà nay cổng cho thấy đã hoàn.

**Credit khi tiền trả lại.** `returnCredit` tính lại từ đầu mỗi lần có thay đổi, dưới khoá dòng `payments`: số tiền còn lại = đã thu trừ các lần hoàn thành công trừ khiếu nại đã thua; credit được giữ = quy tắc đã khoá áp vào số còn lại, không vượt số đã khoá; không có quy tắc hoặc không khớp gói nào thì chia theo tỉ lệ. Hiệu với lần trước là `credit_change`.

**Ẩn danh** (`internal/payment/privacy.go`). Khoản đã xong hẳn mới được ẩn danh: không còn lần trả, lần hoàn, khiếu nại hay webhook nào đang chờ. Khoá giao dịch trước, thanh toán sau, rồi xét lại điều kiện. Bài thử tìm mã khách ở mọi cột của mọi bảng, nên bảng thêm sau này cũng bị xét.

| Cổng | Nguồn và phần chưa kiểm chứng |
|---|---|
| VNPAY | Tài liệu chính thức "truy-van-hoan-tien". Không có lệnh tra từng lần hoàn, nên mất phản hồi thì người phải kết luận |
| ZaloPay | Tài liệu chính thức; đường dẫn tra kết quả hoàn chưa đối chiếu lại được |
| MoMo | **Chưa đối chiếu tài liệu chính thức** (trang không mở được từ môi trường soạn thảo). Trường và chữ ký theo gói `momo-payment` (npm, bên thứ ba); mã kết quả chưa có nguồn xác nhận, mã lạ thì để chờ |
| Stripe | Tài liệu chính thức. Lần hoàn đã `succeeded` rồi mới hỏng thì chưa nhận biết được |
| PayPal | Tài liệu chính thức. Mất phản hồi thì tìm lần hoàn theo `custom_id` trong đơn |
| SePay | Tài liệu chính thức. Chỉ huỷ trọn khoản thẻ trước giờ quyết toán |
| payOS | Không có API |

**Kênh đang hỏng** (`Service.troubled`). Trang chọn cổng xếp kênh xuống cuối kèm ghi chú khi bộ giám sát thấy cổng không trả lời trong 10 phút qua, hoặc ba lần gần nhất trong một giờ của chính kênh đều không mở được. Không ẩn kênh nào, nên đoán sai không làm khách hết cách trả.

Chưa cổng nào được thử hoàn tiền với tài khoản thật.

**Tự mở cửa hàng** (`internal/account/signup.go`, `internal/payment/signup.go`). Tắt cho tới khi đặt `SIGNUP_TERMS_URL`. Trang đăng ký trả lời như nhau dù email đã có tài khoản hay chưa. Hộp thư được gộp về một dạng (`ten+1@`, dấu chấm của Gmail) và chỉ lưu bản băm, nên một hộp thư mở được một cửa hàng; đếm theo hộp thư, theo mạng (IPv6 theo /64) và theo cả hệ thống, dưới một khoá tư vấn. Tài khoản, cửa hàng và quyền quản trị sinh ra trong cùng transaction, sau khi mở link và đặt mật khẩu.

**Hạn mức** (`internal/payment/plan.go`). `merchants.approved_at` trống thì luôn theo gói `trial`; đã duyệt thì theo `plan_id`, hết hạn quá 7 ngày thì về `free`; `plan_id` trống là không có hạn mức (merchant do người vận hành tạo). Xét ngay sau khi chèn khoản thanh toán, dưới khoá dòng `merchants`, nên gọi cùng lúc không lọt và gửi lại cùng `request_id` không bị tính hai lần. Khoản hết hạn, đã huỷ không tính. Hoàn tiền không bao giờ bị hạn mức chặn.

**Thu phí** (`internal/payment/billing.go`). Mua gói tạo một khoản thanh toán ở merchant `BILLING_MERCHANT` và một dòng `invoices` ở merchant mua, giữ giá lúc mua. Khoản đó trả xong thì gói được cộng thời gian đúng một lần, dưới khoá dòng `invoices`; trang Gói tự ghi nhận khi mở, `worker` ghi nhận phần còn lại. Khoản trả muộn sau khi hết hạn thanh toán vẫn được ghi nhận. `plan_price` là giá đã trả, bằng 0 khi người vận hành tặng, nên gói tặng không quy đổi được.

**Báo lừa đảo.** Trang thanh toán của cửa hàng chưa duyệt ghi rõ điều đó kèm website đã đăng ký. Mỗi khoản nhận một lời báo; địa chỉ mạng của người báo lưu dạng băm (dò ngược được nếu cố, nên xoá sau 180 ngày). Ba người khác nhau báo trong 30 ngày thì cửa hàng tự khoá và người vận hành nhận thư.

**Rời đi** (`internal/payment/leave.go`). Xuất dữ liệu theo danh sách cột cho phép, trong một transaction `REPEATABLE READ`; bài thử bắt mọi cột của mọi bảng có `merchant_id` phải nằm ở danh sách giao ra hoặc danh sách giữ lại kèm lý do. Đóng thì đặt `closing_at`, mọi đường tạo khoản mới đều xét cột này; `worker` xoá khi tới hạn và không còn việc cần key cổng. `merchant_keys` bị xoá nên bản mã nào còn sót cũng không mở được, trừ trong bản sao lưu. Kênh đã xoá key đổi `uid` thành `closed-…` và không bao giờ được mở, vì chữ ký kiểm bằng khoá rỗng thì ai cũng làm giả được.

**Giám sát.** `ops.Tick` chạy mỗi phút ở `worker`, một bản làm nhờ khoá tư vấn. Dấu hiệu lấy từ dữ liệu có sẵn, không gọi thử sang cổng. Cổng chỉ bị coi là hỏng khi ít nhất ba yêu cầu và một nửa số yêu cầu trong 15 phút không tới được, ở ít nhất hai merchant nếu có từ hai merchant đang dùng. Sự cố đóng sau 10 phút không thấy lại. Tiến trình nền không tự báo được lúc đang chết: `/status` thấy mốc cuối đã cũ, còn chính nó ghi bù quãng đã mất khi chạy lại.
