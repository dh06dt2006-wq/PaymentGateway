# Module PaymentGateway cho WHMCS

Khách trả hoá đơn WHMCS qua mọi cổng bạn đã bật trong PaymentGateway. Tiền về thẳng tài khoản của bạn ở từng cổng. Cần PHP 7.4 trở lên có `ext-curl`, `ext-mbstring`.

> **Chưa chạy trên WHMCS thật.** WHMCS là phần mềm có bản quyền nên bộ kiểm thử dùng một bản giả, dựng theo tài liệu cho người viết module. Hãy thử trên bản WHMCS dành cho phát triển của bạn trước khi dùng thật.

## Cài

1. Giải nén `paymentgateway-whmcs-….zip` vào **thư mục gốc** của WHMCS; file nằm đúng chỗ trong `modules/gateways/`.
2. Trong trang quản trị PaymentGateway:
   - tab **Tích hợp**: thêm tên miền của WHMCS vào "Trang khách quay về";
   - tab **API key**: tạo key. Muốn hoàn tiền từ WHMCS thì bật thêm quyền hoàn tiền và đặt hạn mức;
   - tab **Webhook**: đặt địa chỉ `https://website-của-bạn/modules/gateways/callback/paymentgateway.php` và cất khoá `whsec_…`.
3. Trong WHMCS, mở phần cài đặt **Payment Gateways**, bật **PaymentGateway**, rồi nhập địa chỉ, API key và khoá webhook.

Mỗi WHMCS nên có merchant riêng trong PaymentGateway.

## Dùng

- **Thu tiền**: khách bấm nút trên hoá đơn, chọn cổng, trả xong thì hoá đơn được ghi nhận khi PaymentGateway xác nhận. Khách quay về sớm có thể thấy "chưa trả" trong vài giây.
- **Giá bằng tiền tệ khác**: bật *Convert To For Processing* của WHMCS và chọn VND hoặc USD. Hoá đơn được ghi đúng số tiền gốc.
- **Hoàn tiền**: bấm hoàn ở giao dịch trong WHMCS. Cổng trả lời chậm thì WHMCS báo lỗi kèm câu "Cổng đang xử lý" trong Gateway Log; khi xong, lần hoàn tự hiện ở hoá đơn. Không rõ kết quả thì bấm lại cùng số tiền là an toàn.
- **Hoàn ở nơi khác và khiếu nại**: lần hoàn làm trên trang của PaymentGateway hay của cổng tự được ghi vào hoá đơn. Khiếu nại thẻ hiện trong Activity Log.

Trạng thái hoá đơn và dịch vụ sau khi hoàn thì bạn tự quyết định, module không tự khoá dịch vụ.

Đổi **System URL** của WHMCS khi còn thanh toán đang chờ thì khoản đó không tự khớp được; Activity Log sẽ báo để bạn ghi bằng tay.

Chưa hỗ trợ lưu thẻ và tự trừ thẻ theo kỳ từ WHMCS.

## Kiểm thử

```sh
scripts/package-sdk.sh 0.1.0 dist
TEST_DATABASE_URL=postgres://… plugins/whmcs/tests/run.sh dist/paymentgateway-whmcs-0.1.0.zip
```
