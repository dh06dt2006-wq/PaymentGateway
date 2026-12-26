# PaymentGateway – Đặc tả chức năng (Spec)

Trạng thái: **đã chốt các lựa chọn ở mục 7** · Cập nhật: 2026-12-25 · Thiết kế kỹ thuật: [TECHNICAL_DESIGN.md](TECHNICAL_DESIGN.md)

> **Hướng đi đã đổi ngày 2026-12-26.** Dịch vụ là **cầu nối thanh toán**, không phải ví: xem [PLUGIN_PLAN.md](PLUGIN_PLAN.md) và [INTEGRATION.md](INTEGRATION.md). Phần nạp tiền, số dư, trừ và hoàn số dư dưới đây mô tả chế độ giữ số dư, nay tắt mặc định. Phần cổng, cấu hình, đối soát và phân quyền vẫn đúng.

## 1. Mục tiêu

Một dịch vụ viết bằng Go, đứng giữa hệ thống của bạn và các cổng thanh toán / ví điện tử. Hệ thống của bạn chỉ gọi **một API duy nhất** để nạp tiền (topup). Việc khác biệt giữa các cổng nằm trọn trong dịch vụ này.

Nguyên tắc xuyên suốt:

1. Tiền chỉ được cộng khi **cổng xác nhận**, qua webhook có chữ ký hợp lệ hoặc truy vấn trực tiếp. Không bao giờ dựa vào trình duyệt quay về.
2. Một giao dịch được cộng tiền **tối đa một lần**, dù webhook lặp hay đến đồng thời.
3. Key tích hợp không bao giờ nằm ở dạng rõ trong database, log hay giao diện.
4. Dữ liệu, key và số dư của các merchant tách biệt hoàn toàn.
5. Thêm cổng mới không phải sửa phần lõi, database hay giao diện cấu hình.

## 2. Phạm vi

| Trong phạm vi | Ngoài phạm vi (giai đoạn này) |
|---|---|
| Nạp tiền qua nhiều cổng | Hoàn tiền (refund), chi hộ / rút tiền |
| Số dư và sổ cái theo tài khoản, trừ và hoàn lại số dư | Rút tiền, chuyển số dư giữa tài khoản |
| Quản lý cấu hình cổng, key mã hoá | Tự nạp qua VNPay, MoMo, ZaloPay |
| Lưu thẻ ở phía cổng, nạp định kỳ, nạp theo ngưỡng, trừ số dư | |
| Lịch sử giao dịch, đối soát | Hạch toán phí cổng, xuất hoá đơn |
| Nhiều merchant độc lập | Thu phí merchant, merchant tự đăng ký |
| Báo kết quả về hệ thống của merchant | |

Dịch vụ không nhận hay lưu số thẻ; người dùng luôn nhập thông tin trên trang của cổng.

### Cổng tích hợp

| Cổng | Loại | Tiền tệ | Giai đoạn |
|---|---|---|---|
| VNPay | ATM, thẻ quốc tế, VNPAY-QR | VND | 1 |
| MoMo | Ví điện tử | VND | 1 |
| ZaloPay | Ví điện tử | VND | 1 |
| payOS | Chuyển khoản VietQR | VND | 1 |
| Stripe Checkout | Thẻ quốc tế | VND, USD | 1 |
| Mock | Giả lập, chỉ bật ở môi trường dev | VND | 1 |
| PayPal, OnePay, ShopeePay, VNPT Money… | | | Sau, thêm theo nhu cầu |

"Tất cả các cổng" được đáp ứng bằng kiến trúc plugin. Mỗi cổng mới vẫn cần một adapter và tài khoản merchant riêng.

## 3. Vai trò

| Vai trò | Quyền |
|---|---|
| **Quản trị nền tảng** | Tạo, khoá merchant và người dùng; xem mọi merchant |
| **Hệ thống tích hợp** (API key) | Tạo topup, tra cứu giao dịch và số dư của đúng một merchant |
| **Viewer** | Xem giao dịch, lịch sử số dư, đối soát |
| **Operator** | Viewer + đồng bộ giao dịch, chạy và xử lý đối soát |
| **Admin** | Operator + cấu hình cổng, API key, người dùng của merchant, duyệt giao dịch lệch tiền |

Viewer, Operator và Admin được gán **theo từng merchant**. Một người có thể thuộc nhiều merchant với vai trò khác nhau.

### Merchant

- **MER-1** Mỗi merchant có kênh, API key, số dư, giao dịch, đối soát và webhook riêng.
- **MER-2** Mã tài khoản, mã kênh và mã yêu cầu chỉ cần duy nhất trong một merchant.
- **MER-3** Truy cập dữ liệu của merchant khác trả về "không tìm thấy", không tiết lộ là có tồn tại.
- **MER-4** Khoá merchant thì API key ngừng hoạt động, nhưng webhook của giao dịch đang chờ vẫn được xử lý để không mất tiền khách.

## 4. Yêu cầu chức năng

### 4.1 Nạp tiền

- **TOP-1** Hệ thống tích hợp gửi: mã yêu cầu, tài khoản nhận, số tiền, kênh thanh toán, URL quay về. Nhận lại link thanh toán và/hoặc dữ liệu QR.
- **TOP-2** Gửi lại cùng mã yêu cầu trả về giao dịch cũ, không tạo mới. Cùng mã nhưng khác nội dung thì báo lỗi.
- **TOP-3** Kiểm tra kênh đang bật và số tiền trong hạn mức min/max của kênh.
- **TOP-4** Khi cổng xác nhận thành công và **đúng số tiền**, cộng số dư và ghi sổ cái trong cùng một thao tác.
- **TOP-5** Số tiền cổng báo khác số tiền yêu cầu: không cộng, chuyển trạng thái **Cần kiểm tra**. Admin duyệt cộng theo số thực nhận hoặc từ chối, bắt buộc ghi lý do.
- **TOP-6** Giao dịch chưa có kết quả được hỏi lại cổng định kỳ, nên mất webhook không làm mất tiền của khách.
- **TOP-7** Quá hạn thì chuyển **Hết hạn**. Nếu sau đó cổng vẫn xác nhận đã thu tiền thì vẫn được cộng.
- **TOP-8** Khi giao dịch có kết quả cuối, dịch vụ gửi webhook có chữ ký về hệ thống của bạn, tự gửi lại nếu lỗi.

Trạng thái giao dịch: **Chờ thanh toán**, **Thành công**, **Thất bại**, **Hết hạn**, **Cần kiểm tra**. Thành công là trạng thái cuối, không đảo ngược.

### 4.2 Quản lý cấu hình (settings)

- **SET-1** Tạo nhiều **kênh** cho cùng một cổng, ví dụ `vnpay-main` và `vnpay-chi-nhanh-2`.
- **SET-2** Form cấu hình tự sinh theo khai báo của từng cổng; mỗi cổng có bộ trường riêng.
- **SET-3** Bật/tắt kênh, đặt tên hiển thị, tiền tệ, min/max. Kênh tắt không nhận topup mới nhưng vẫn xử lý webhook của giao dịch cũ.
- **SET-4** Trường bí mật chỉ ghi, không đọc lại: giao diện chỉ hiện "Đã thiết lập". Để trống nghĩa là giữ giá trị cũ.
- **SET-5** Màn hình kênh hiện sẵn URL webhook để dán vào trang quản trị của cổng.
- **SET-6** Mọi thay đổi được ghi nhật ký: ai, lúc nào, trường nào. Không ghi giá trị bí mật.
- **SET-7** Đổi khoá mã hoá chính (rotation) mà không phải nhập lại key các cổng.

### 4.3 Lịch sử giao dịch

- **TXN-1** Lọc theo thời gian, kênh, trạng thái, tài khoản, mã giao dịch nội bộ hoặc mã của cổng; có phân trang.
- **TXN-2** Trang chi tiết: dòng thời gian trạng thái, bút toán sổ cái, webhook đã nhận, lần báo về hệ thống của bạn.
- **TXN-3** Nút **Đồng bộ** hỏi lại cổng ngay lập tức.
- **TXN-4** Xuất CSV theo bộ lọc.

### 4.4 Đối soát

- **REC-1** **Đối soát qua API**: chọn kênh và khoảng ngày, dịch vụ hỏi cổng từng giao dịch và so sánh. Tự chạy hằng ngày cho ngày hôm trước.
- **REC-2** **Đối soát qua file**: tải lên file CSV của cổng, chọn cột tương ứng, so sánh hai chiều.
- **REC-3** Phân loại chênh lệch:

| Loại | Ý nghĩa | API | File |
|---|---|:-:|:-:|
| Lệch số tiền | Hai bên cùng có, khác số tiền | ✓ | ✓ |
| Lệch trạng thái | Cổng đã thu nhưng hệ thống chưa cộng, hoặc ngược lại | ✓ | ✓ |
| Thiếu phía cổng | Hệ thống đã cộng, cổng không có | ✓ | ✓ |
| Thiếu phía hệ thống | Cổng đã thu, hệ thống không có giao dịch | – | ✓ |
| Trùng dòng | Một giao dịch xuất hiện nhiều lần trong file | – | ✓ |

- **REC-4** Báo cáo gồm số lượng khớp/lệch và tổng tiền hai phía.
- **REC-5** Đối soát **không tự sửa số dư**. Người vận hành bấm **Đồng bộ** (cổng xác nhận mới cộng) hoặc đánh dấu đã xử lý kèm ghi chú.

Đối soát qua API không thể thấy khoản tiền mà hệ thống chưa từng biết, vì phải có mã để hỏi. Do đó nên chạy thêm đối soát file theo kỳ quyết toán.

### 4.5 Tự động nạp

- **AUTO-1** Khách lưu thẻ trên trang của cổng. Dịch vụ chỉ giữ mã tham chiếu, 4 số cuối và ngày hết hạn.
- **AUTO-2** Thẻ chỉ dùng được cho đúng tài khoản và merchant đã lưu nó.
- **AUTO-3** Nạp theo lịch: hằng ngày, tuần hoặc tháng. Lượt lỡ do ngừng dịch vụ không được trừ bù.
- **AUTO-4** Nạp theo ngưỡng: số dư **dưới** ngưỡng thì nạp, có giới hạn số lần trong 24 giờ. Mỗi ví tối đa một quy tắc theo ngưỡng.
- **AUTO-5** Không bắt đầu lượt mới khi lượt trước chưa rõ kết quả. Dịch vụ dừng giữa chừng rồi chạy lại không trừ thẻ hai lần.
- **AUTO-6** Trừ thẻ lỗi thì thử lại sau 24 giờ; lỗi 3 lần liên tiếp hoặc lỗi không thể tự khỏi thì tạm dừng và báo merchant.
- **AUTO-7** Gỡ thẻ có hiệu lực ngay, huỷ mọi lịch dùng thẻ và gỡ cả ở phía cổng.
- **AUTO-8** Hệ thống tích hợp trừ số dư qua API; không bao giờ trừ quá số dư, cùng mã yêu cầu chỉ trừ một lần.
- **AUTO-9** Hoàn lại được một phần hoặc toàn bộ một lần trừ. Tổng đã hoàn không vượt số đã trừ, cùng mã yêu cầu chỉ hoàn một lần. Tiền chỉ về số dư, không về thẻ.
- **AUTO-10** Trang lịch sử số dư liệt kê mọi lần nạp, trừ, hoàn kèm số dư sau mỗi lần; lọc theo tài khoản, loại và ngày; xuất CSV theo bộ lọc.
- **AUTO-11** Quản trị hoàn được một lần trừ trên trang quản trị: bắt buộc có lý do, ghi nhật ký và báo webhook `debit.refunded`.

## 5. Yêu cầu phi chức năng

| Hạng mục | Yêu cầu |
|---|---|
| Tiền tệ | Số nguyên theo đơn vị nhỏ nhất; không dùng số thực |
| Tính đúng | Tổng sổ cái của một tài khoản luôn bằng số dư |
| Webhook | Chỉ báo thành công cho cổng sau khi đã ghi database |
| Vận hành | Chạy được nhiều bản song song; một file chạy + PostgreSQL |
| Bảo mật | HTTPS bắt buộc ở production; key mã hoá AES-256-GCM; mật khẩu băm |
| Múi giờ | Lưu UTC; hiển thị và chốt ngày đối soát theo giờ Việt Nam |
| Giao diện | Tiếng Việt |

## 6. Tiêu chí nghiệm thu

1. Gửi 50 webhook thành công đồng thời cho một giao dịch: số dư chỉ tăng một lần.
2. Webhook sai chữ ký, hoặc đúng chữ ký nhưng của kênh khác: không thay đổi giao dịch.
3. Webhook báo 10.000đ cho giao dịch 100.000đ: không cộng, vào "Cần kiểm tra".
4. Không gửi webhook: bộ quét vẫn cộng tiền đúng sau khi cổng xác nhận.
5. Dump database không chứa key ở dạng rõ; chép bản mã sang kênh khác thì không giải mã được.
6. File đối soát mẫu có đủ 5 loại lệch: báo cáo nhận ra đúng cả 5.
7. Hai merchant dùng cùng mã tài khoản, mã kênh, mã yêu cầu: dữ liệu và số dư không ảnh hưởng nhau.
8. Mỗi cổng chạy thành công một giao dịch thật trên **sandbox** với tài khoản merchant của bạn.

## 7. Quyết định đã chốt (2026-12-25)

| # | Nội dung | Quyết định |
|---|---|---|
| Q1 | Nơi giữ số dư | Dịch vụ này giữ số dư và sổ cái |
| Q2 | Cổng giai đoạn 1 | VNPay, MoMo, ZaloPay, payOS, Stripe |
| Q3 | Khoá mã hoá chính | Biến môi trường |
| Q4 | Mô hình | Nhiều merchant tách biệt |
| Q5 | File đối soát | CSV |
