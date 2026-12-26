# Kế hoạch: đưa PaymentGateway thành core dạng plugin cho bên thứ ba

Trạng thái: **đề xuất, chưa viết code** · 2026-12-26 · Nền tảng hiện có: [SPEC.md](SPEC.md), [TECHNICAL_DESIGN.md](TECHNICAL_DESIGN.md)

## 1. Kết luận

- **Một core, hai cách chạy.** Cùng một bản Go hiện tại, cùng API. *Private* là bên thứ ba tự chạy trên hạ tầng của họ. *Trung tâm* là bạn chạy một nơi cho nhiều bên.
- **Không phụ thuộc ngôn ngữ nhờ HTTP, không phải nhờ thư viện.** Core là một dịch vụ riêng. Bên thứ ba chỉ cần gửi được HTTPS và tính được HMAC-SHA256.
- **Plugin phải thật mỏng.** Nó chỉ tạo phiên thanh toán, chuyển khách đi và nhận kết quả. Nó không bao giờ giữ key của VNPay, MoMo, Stripe…
- **Khách chọn cổng trên trang thanh toán do core phục vụ**, nên thêm cổng mới không phải cập nhật plugin.
- **Làm bản private trước, trung tâm sau.** Bản trung tâm giữ key của nhiều bên, nên phải qua phần gia cố bảo mật và kiểm thử xâm nhập độc lập rồi mới mở.

## 2. Kiến trúc

```mermaid
flowchart LR
  K[Khách] --> A[Ứng dụng bên thứ ba]
  A --- P[Plugin mỏng]
  P -- "1. tạo phiên, có chữ ký" --> C
  A -- "2. chuyển khách" --> H[Trang thanh toán]
  subgraph Core [Core Go: private hoặc trung tâm]
    H --- C[API và quyết toán]
    C --- G[Adapter VNPay, MoMo, ZaloPay, payOS, Stripe]
  end
  G -- "3. thanh toán" --> X[Cổng]
  X -- "4. webhook" --> C
  C -- "5. webhook có chữ ký" --> P
  P -- "6. hỏi lại trước khi giao hàng" --> C
```

| Lớp | Nội dung | Phụ thuộc ngôn ngữ |
|---|---|:-:|
| Hợp đồng | OpenAPI, định dạng webhook, cách ký, bộ dữ liệu kiểm thử chung | Không |
| Trang thanh toán | Chọn cổng, QR, trạng thái; do core phục vụ | Không |
| SDK | Ký request, kiểm tra webhook; client sinh từ OpenAPI | Có, rất mỏng |
| Plugin nền tảng | Gắn SDK vào WooCommerce, Odoo, v.v. | Có, rất mỏng |

### Hai cách chạy

| | Private | Trung tâm |
|---|---|---|
| Ai chạy core và database | Bên thứ ba | Bạn |
| Ai giữ key cổng và khoá chính | Bên thứ ba, bạn không thấy | Bạn, mã hoá riêng cho từng bên |
| Bên thứ ba cần | Máy chạy được Docker và PostgreSQL | Chỉ cần cài plugin rồi bấm kết nối |
| Một nơi bị chiếm thì ảnh hưởng | Một bên | Có thể là mọi bên, nên chuẩn bảo mật cao hơn |
| Core ngừng | Chỉ bên đó ngừng nhận tiền | Mọi bên ngừng nhận tiền |
| Hợp với | Ngân hàng, doanh nghiệp, bên có đội vận hành | Shop nhỏ, hosting dùng chung |

Đổi từ cách này sang cách kia chỉ cần thay địa chỉ core và khoá kết nối trong plugin; code ứng dụng giữ nguyên. Lịch sử giao dịch và thẻ đã lưu không tự chuyển theo.

### Phương án không chọn

| Phương án | Lý do bỏ |
|---|---|
| Viết lại core cho từng ngôn ngữ | Mỗi bản có lỗi tiền bạc và lỗi chữ ký riêng, không thể kiểm soát hết |
| Nhúng core làm thư viện (FFI, WASM) | Ứng dụng chủ bị chiếm là mất key cổng; khó chạy bộ quét và webhook |
| JavaScript gọi thẳng API từ trình duyệt | Lộ khoá, sửa được số tiền |
| Cho bên ngoài nạp adapter cổng vào tiến trình | Adapter đó đọc được mọi key. Adapter chỉ do bạn duyệt và biên dịch cùng core |

## 3. Luồng thanh toán

1. Máy chủ ứng dụng gọi `POST /api/v1/checkout_sessions` với mã đơn, số tiền, tiền tệ, URL quay về. Core trả một mã phiên ngẫu nhiên và URL; phiên có hạn ngắn.
2. Ứng dụng chuyển khách tới URL bằng HTTP redirect từ máy chủ. Số tiền không đi qua trình duyệt nên khách không sửa được.
3. Khách chọn cổng và trả tiền trên trang của cổng.
4. Core xác nhận với cổng, rồi gửi webhook có chữ ký.
5. Plugin kiểm tra chữ ký, thời điểm, tin trùng, rồi **gọi API hỏi lại** và so mã đơn, số tiền, tiền tệ trước khi đánh dấu đã trả.
6. URL quay về chỉ để hiển thị, không bao giờ dùng làm bằng chứng đã trả tiền.

Bản đầu dùng chuyển trang. Cửa sổ bật lên hay iframe để sau: chúng đưa thêm script và nguy cơ clickjacking vào trang của bên thứ ba, và làm phạm vi PCI DSS rộng hơn.

### Thay đổi lớn nhất ở core: thanh toán đơn hàng

Core hiện chỉ có **nạp số dư**: tiền xác nhận xong luôn cộng vào ví của `account_ref`. Đa số bên thứ ba cần **trả tiền cho một đơn hàng**, không cần ví. Cần thêm mục đích `order`: vẫn qua cùng hàm quyết toán, chống trùng, đối soát và xử lý lệch tiền, nhưng không tạo ví hay bút toán số dư. Mục đích `topup` giữ nguyên cho ứng dụng có ví.

Thanh toán đơn hàng cũng kéo theo **hoàn tiền về cổng**, hiện chưa có. Bản đầu có thể để bên thứ ba hoàn trên trang của cổng, nhưng cần làm trước khi mở rộng.

## 4. Bảo mật

### 4.1 Nguyên tắc

1. Coi website của bên thứ ba là nơi **có thể bị chiếm**. Khoá trong plugin bị lộ cũng không được rút, trừ hay chuyển tiền của ai.
2. Key cổng chỉ nhập ở core, không đi qua plugin.
3. Chỉ cổng xác nhận mới là đã trả tiền.
4. Không rõ kết quả thì giữ chờ, không đoán.
5. Mặc định đóng: quyền, tên miền quay về, tính năng phải được bật rõ ràng.

### 4.2 Đã có

Key cổng mã hoá AES-256-GCM có gắn ngữ cảnh và đổi được khoá; API key chỉ lưu dạng băm; webhook ra có HMAC và thời điểm; chống SSRF; quyết toán chống trùng; sổ cái và nhật ký không sửa xoá được; dữ liệu tách theo merchant; image không có shell và không chạy bằng root.

### 4.3 Còn thiếu, đã đối chiếu trong code

| # | Lỗ hổng hiện tại | Hậu quả | Cách làm | Cần cho |
|---|---|---|---|---|
| S1 | API key có toàn quyền | Lộ key ở website là trừ được số dư, trừ được thẻ đã lưu | Quyền theo khoá. Khoá plugin chỉ có `checkout:create` và `payment:read` | Cả hai |
| S2 | Khoá gửi nguyên trong mỗi request, không hết hạn | Lộ qua log hoặc proxy là dùng được mãi | Ký HMAC trên phương thức, đường dẫn, nội dung, thời điểm và nonce; tuỳ chọn giới hạn IP; khoá có hạn | Cả hai |
| S3 | `return_url` nhận mọi địa chỉ, kể cả `http` | Mượn tên miền thanh toán để lừa khách sang trang giả | Danh sách tên miền được phép theo từng merchant, chỉ HTTPS | Cả hai |
| S4 | API không giới hạn tần suất | Dò mã, tạo đơn rác, làm nghẽn các bên khác | Giới hạn theo khoá, merchant, IP; hạn mức số tiền mỗi ngày | Cả hai |
| S5 | Quản trị chỉ đăng nhập bằng mật khẩu | Lộ mật khẩu là đổi được key cổng để tiền về tài khoản kẻ gian | Bắt buộc xác thực hai lớp (TOTP, sau đó passkey); xác nhận lại khi sửa key, tạo khoá, hoàn tiền; email báo mọi thay đổi | Cả hai |
| S6 | Đổi khoá ký webhook có hiệu lực ngay | Đổi khoá là đứt webhook, nên người dùng ngại đổi | Ký song song khoá cũ và mới trong thời gian chuyển | Cả hai |
| S7 | Một `MASTER_KEYS` trong biến môi trường giải mã được mọi merchant | Chiếm tiến trình là lấy hết key | Mỗi merchant một khoá dữ liệu, bọc bởi KMS hoặc HSM; ghi nhật ký mỗi lần mở khoá | Trung tâm |
| S8 | Web công khai, quản trị và tác vụ nền chung một tiến trình | Lỗi ở trang công khai chạm tới mọi thứ | Tách ba tiến trình; quản trị ở tên miền riêng; chỉ tiến trình gọi cổng được mở khoá | Trung tâm |
| S9 | Tách merchant chỉ dựa vào câu truy vấn | Quên một điều kiện là lộ chéo | Thêm Row-Level Security của PostgreSQL làm lớp chặn thứ hai; test tự quét mọi API bằng merchant khác | Trung tâm |
| S10 | Bản phát hành chưa có chữ ký | Plugin hoặc image bị tráo | Ký image và gói plugin, SBOM, quét thư viện, build lặp lại được | Cả hai |

### 4.4 Kết nối plugin với core trung tâm

Không bắt người dùng chép khoá bằng tay:

1. Chủ website bấm **Kết nối** trong plugin và được chuyển tới trang trung tâm.
2. Họ đăng nhập hai lớp, thấy rõ tên miền và quyền được xin, rồi đồng ý.
3. Trung tâm trả một mã dùng một lần, hết hạn sau vài phút, chỉ về đúng tên miền đã khai. Mã gắn với PKCE nên bị chặn giữa đường cũng vô dụng.
4. **Máy chủ** của plugin đổi mã lấy khoá riêng cho lần cài đó. Khoá không đi qua trình duyệt.
5. Mỗi website là một kết nối riêng, xem và ngắt được ngay từ trang quản trị.

Trong plugin, chủ website chỉ chỉnh thứ vô hại: tên hiển thị, trạng thái đơn, bật tắt. Key cổng, hạn mức và cổng được dùng nằm ở core.

### 4.5 Kiểm chứng

- **Bộ kiểm thử chung** mà mọi SDK và plugin phải qua: chữ ký sai, webhook lặp, webhook cũ, sai số tiền, sai tiền tệ, sai mã đơn, webhook tới trước khi khách quay về, mất phản hồi khi tạo phiên.
- Fuzz phần đọc webhook của từng cổng; quét mã và thư viện ở mỗi lần đẩy code.
- **Kiểm thử xâm nhập bởi bên độc lập** trước khi bản trung tâm nhận khách đầu tiên.
- Kịch bản ứng cứu đã diễn tập: lộ khoá plugin, lộ key cổng, lộ khoá chính, chiếm tài khoản quản trị.

## 5. Pháp lý, cần luật sư xác nhận trước khi mở bản trung tâm

Đây là điều tôi tìm được, không phải tư vấn pháp lý.

- **Dòng tiền:** Nghị định 52/2024/NĐ-CP xếp cổng thanh toán, hỗ trợ thu hộ chi hộ và ví điện tử vào dịch vụ trung gian thanh toán, bên không phải ngân hàng cần giấy phép của Ngân hàng Nhà nước. Nghị định 436/2026/NĐ-CP (05/12/2026) vừa sửa đổi. Vì vậy kế hoạch này giả định **mỗi bên dùng key của chính họ và tiền về thẳng tài khoản của họ**. Mô hình đó vẫn cần luật sư xác nhận có thuộc diện cấp phép không.
- **Số dư:** giữ số dư của khách thay cho nhiều bên có thể bị xem là ví điện tử. Đề xuất tắt `topup` ở bản trung tâm cho tới khi có ý kiến pháp lý.
- **Dữ liệu cá nhân:** Luật 91/2025/QH15 có hiệu lực từ 01/01/2026. Bản trung tâm xử lý dữ liệu thay các bên, nên cần hợp đồng xử lý dữ liệu, thời hạn lưu, và quy trình báo vi phạm (các nguồn nêu mốc 72 giờ).
- **PCI DSS:** khách luôn nhập thẻ trên trang của cổng. Website dùng iframe chịu thêm điều kiện về script; với chuyển trang, các nguồn chưa thống nhất. Cần đơn vị đánh giá xác nhận phạm vi cho cả bạn và bên thứ ba.

Nguồn: [Deloitte về Nghị định 52](https://www2.deloitte.com/content/dam/Deloitte/vn/Documents/tax/vn-tax-alert-decree-52-non-cash-payment-vi.pdf) · [Văn bản hợp nhất về thanh toán không dùng tiền mặt](https://datafiles.chinhphu.vn/cpp/files/vbpq/2026/12/123-vbhn-nhnn.signed.pdf) · [Luật 91/2025/QH15](https://thuvienphapluat.vn/van-ban/Bo-may-hanh-chinh/Luat-Bao-ve-du-lieu-ca-nhan-2025-so-91-2025-QH15-625628.aspx) · [PCI SSC về SAQ A](https://blog.pcisecuritystandards.org/faq-clarifies-new-saq-a-eligibility-criteria-for-e-commerce-merchants)

## 6. Lộ trình

Mỗi giai đoạn chỉ bắt đầu khi giai đoạn trước đạt tiêu chí.

| Giai đoạn | Làm gì | Xong khi |
|---|---|---|
| **P0 Cổng thật** | Thử sandbox, rồi một khoản tiền nhỏ, với ít nhất một cổng Việt Nam và Stripe | Trả tiền, webhook, tra cứu, đối soát đều chạy với cổng thật |
| **P1 Hợp đồng và bảo mật nền** | Thanh toán đơn hàng, phiên thanh toán, trang chọn cổng, OpenAPI; S1 đến S6 | Khoá plugin không trừ được tiền hay thẻ; bộ kiểm thử chung chạy qua |
| **P2 Bản private** | Gói cài Docker có trang thiết lập lần đầu, lệnh tự kiểm tra cấu hình, sao lưu và khôi phục, nâng cấp; S10 | Người ngoài cài được chỉ bằng tài liệu; khôi phục được từ bản sao lưu |
| **P3 SDK và plugin đầu tiên** | Một SDK, một plugin nền tảng, một ứng dụng mẫu gọi HTTP thuần không dùng SDK | Mua một đơn trọn vẹn; qua bộ kiểm thử chung |
| **P4 Bản trung tâm** | Kết nối bằng một nút, S7 đến S9, giám sát, trang trạng thái, hoàn tiền về cổng | Kiểm thử xâm nhập không còn lỗi nghiêm trọng; có ý kiến pháp lý; chạy thử với vài bên quen |
| **P5 Mở rộng** | Thêm plugin, SDK, cửa sổ bật lên, tự đăng ký | Theo nhu cầu thật |

**P0 là điều kiện bắt buộc.** Hiện chưa cổng nào được thử với tài khoản thật. Phát hành plugin lúc này là nhân lỗi, nếu có, ra mọi nơi cài đặt.

### Rủi ro chính

| Rủi ro | Giảm thiểu |
|---|---|
| Hosting dùng chung không chạy được bản private | Hướng họ sang bản trung tâm; không làm bản rút gọn kém an toàn |
| Bên cài private không cập nhật bản vá | Báo có bản mới trong trang quản trị, công bố lỗi bảo mật, hỗ trợ bản cũ có thời hạn |
| Bên cài private làm mất khoá chính | Trang thiết lập bắt xác nhận đã sao lưu khoá; lệnh kiểm tra bản sao lưu |
| Bản trung tâm ngừng làm mọi bên ngừng | Chạy nhiều bản, database dự phòng, webhook xếp hàng gửi lại |
| Thay đổi API làm hỏng plugin cũ | API có phiên bản, chỉ thêm không bớt trong `v1`, bộ kiểm thử chạy với plugin cũ |

## 7. Quyết định cần chốt

| # | Câu hỏi | Đề xuất |
|---|---|---|
| D1 | Bên thứ ba trả tiền đơn hàng, nạp ví, hay cả hai? | Cả hai ở private; trung tâm chỉ đơn hàng |
| D2 | Ở bản trung tâm, tiền về đâu? | Về thẳng tài khoản của từng bên |
| D3 | Nền tảng nào được làm plugin đầu tiên? | WooCommerce, nếu chưa có khách cụ thể |
| D4 | Làm cách nào trước? | Private trước, trung tâm sau |
