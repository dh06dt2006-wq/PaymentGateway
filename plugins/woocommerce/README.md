# PaymentGateway cho WooCommerce

Khách trả tiền qua VNPAY, MoMo, ZaloPay, payOS, Stripe… bằng dịch vụ PaymentGateway của bạn. Tiền về thẳng tài khoản của bạn, và key của các cổng không nằm trên website bán hàng.

Cần WordPress 6.5, WooCommerce 9.0, PHP 7.4 trở lên; website dùng HTTPS và bán bằng VND hoặc USD.

## Cài đặt

1. Trong WordPress, vào **Plugin → Cài mới → Tải plugin lên**, chọn `paymentgateway-woocommerce-….zip` rồi kích hoạt.
2. Mở **WooCommerce → Cài đặt → Thanh toán → PaymentGateway**. Trang này hiện sẵn địa chỉ webhook và tên miền để chép.
3. Sang trang quản trị PaymentGateway:
   - Tab **Tích hợp**: khai tên miền được quay về.
   - Tab **Webhook**: dán địa chỉ webhook, chép khoá `whsec_…`.
   - Tab **API key**: tạo key với quyền mặc định, chép key `pgs_…`. Nên giới hạn theo IP máy chủ web.
4. Về WooCommerce, dán địa chỉ PaymentGateway cùng hai khoá, bật phương thức và lưu. Trang báo ngay có kết nối được không và khách sẽ trả được qua những cổng nào.
5. Bấm **Gửi thử** ở tab Webhook của PaymentGateway. Tải lại trang cài đặt phải thấy "Webhook hợp lệ gần nhất".
6. Đặt thử một đơn nhỏ.

Chạy được với trang thanh toán dạng khối lẫn dạng cũ, và với cách lưu đơn mới của WooCommerce (HPOS).

### Không để khoá trong database

Ai đọc được database hay bản sao lưu của website thì đọc được khoá. Để tránh, đặt trong `wp-config.php` thay vì nhập ở trang cài đặt:

```php
define('PAYMENTGATEWAY_API_KEY', 'pgs_…');
define('PAYMENTGATEWAY_WEBHOOK_SECRET', 'whsec_…');
```

## Đơn hàng thay đổi thế nào

| Chuyện gì xảy ra | Đơn hàng |
|---|---|
| Tiền về đủ | **Đang xử lý**, ghi chú cổng và mã giao dịch |
| Khách huỷ hoặc hết hạn | Vẫn **Chờ thanh toán**, khách trả lại được |
| Tiền về thiếu, thừa hoặc sai loại tiền | **Tạm giữ**, ghi chú số tiền; bạn quyết định |
| Khách trả hai lần | Giữ nguyên, ghi chú số cần hoàn |
| Đơn đã bị huỷ rồi tiền mới về | Sống lại thành **Đang xử lý** |
| Đơn đã đổi sang cách trả khác rồi tiền mới về | Giữ nguyên, ghi chú để bạn đối chiếu |

- Không nhận được webhook thì plugin tự hỏi lại khi khách quay về, sau 10 phút, 45 phút và một ngày. Trong trang đơn hàng, mục **Hành động** có nút hỏi lại ngay.
- WooCommerce tự huỷ đơn chưa trả sau một thời gian. Plugin hỏi PaymentGateway trước, nên đơn khách đang trả hoặc đã trả không bị huỷ nhầm.
- **Hoàn tiền**: bấm hoàn ngay trong trang đơn hàng, toàn bộ hoặc một phần. API key phải bật mục **Hoàn tiền cho khách** và có hạn mức mỗi ngày.
  - Cổng xử lý chậm thì đơn có ghi chú "cổng đang xử lý", rồi thêm ghi chú khi có kết quả. **Thấy ghi chú KHÔNG hoàn được thì khách chưa nhận tiền**, dù WooCommerce đã ghi sổ.
  - Báo "chưa biết đã hoàn được chưa" thì bấm hoàn lại đúng số tiền đó; khách không bị hoàn hai lần.
  - payOS không có API hoàn tiền: hoàn trên trang của payOS rồi bấm hoàn thủ công trong WooCommerce để ghi sổ. Khoản khách trả trùng thì hoàn ở trang quản trị PaymentGateway.

## Khi có trục trặc

| Hiện tượng | Cách xử lý |
|---|---|
| Không thấy phương thức ở trang thanh toán | Chưa bật, thiếu khoá, hoặc cửa hàng dùng tiền khác VND và USD |
| Khách bấm đặt hàng thì báo lỗi | Xem **WooCommerce → Trạng thái → Nhật ký**, nguồn `paymentgateway`. Hay gặp: chưa khai tên miền ở tab Tích hợp |
| Đơn đã trả mà không đổi trạng thái | Xem dòng webhook gần nhất ở trang cài đặt. Plugin bảo mật hay tường lửa có thể đang chặn `wc-api` |

## Kiểm thử

Mỗi thay đổi được chạy trên WordPress thật với bộ kiểm thử chung và một lượt mua hàng trọn vẹn:

```sh
scripts/package-php.sh 0.1.0 dist
plugins/woocommerce/tests/run.sh dist/paymentgateway-woocommerce-0.1.0.zip <image core> wordpress:php8.4-apache woocommerce.zip
```
