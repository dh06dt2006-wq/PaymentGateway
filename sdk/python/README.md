# SDK Python cho PaymentGateway

Ký yêu cầu, tạo và xem thanh toán, hoàn tiền, kiểm tra webhook. Cần Python 3.9 trở lên, không kéo theo thư viện nào, có sẵn kiểu. **Chỉ dùng ở máy chủ.**

## Cài

SDK chưa có trên PyPI. Tải `paymentgateway-python-….tar.gz` ở trang phát hành, rồi:

```sh
pip install ./paymentgateway-python-1.0.0.tar.gz
```

Đừng cài theo tên từ PyPI: gói trùng tên ở đó, nếu có, không phải của dự án này.

## Tạo thanh toán

```python
import os
import paymentgateway as pgw

pay = pgw.Client("https://pay.example.com", os.environ["PAYMENTGATEWAY_API_KEY"])

p = pay.create_payment(
    "order-1042",                       # theo mã đơn, gửi lại vẫn là một thanh toán
    pgw.to_minor("100000", "VND"),      # đơn vị nhỏ nhất, không dùng float
    "VND",
    return_url="https://shop.example/xong",
)
return redirect(p["checkout_url"])
```

Mất câu trả lời thì SDK tự gửi lại một lần. Vẫn lỗi thì ném `paymentgateway.Error`; `is_temporary` cho biết gửi lại sau có ích hay không.

## Nhận webhook

Cần **nguyên văn** nội dung nhận được: `request.body` với Django, `request.get_data()` với Flask, `await request.body()` với FastAPI.

```python
try:
    event = pgw.parse_webhook(request.headers.get("X-Signature"), request.get_data(), os.environ["PAYMENTGATEWAY_WEBHOOK_SECRET"])
except pgw.SignatureError:
    return "", 401
if event["type"] == "payment.paid":
    p = pay.get_payment(event["data"]["id"])            # luôn hỏi lại, đừng tin nội dung tin
    # Tìm đơn theo p["request_id"], rồi:
    if pgw.is_paid(p, "order-1042", 100000, "VND"):
        ...  # UPDATE orders SET paid = true WHERE id = %s AND paid = false, chỉ giao khi đổi đúng một dòng
return "", 200
```

Lỗi khi xử lý thì trả mã 5xx, tin sẽ được gửi lại. Với Django, tắt kiểm tra CSRF cho riêng đường dẫn này; chữ ký thay cho nó.

## Hoàn tiền

```python
r = pay.create_refund(p["id"], "order-1042-hoan-1", 40000, "Trả hàng")
```

Key phải được bật quyền hoàn tiền và có hạn mức mỗi ngày. `status` là `pending` khi cổng chưa trả lời; khi đó chờ webhook `refund.succeeded` hay `refund.failed`. Lỗi có `is_temporary` thì gửi lại **đúng `request_id` cũ**, vì tiền có thể đã được hoàn.

## Nút Kết nối

```python
# Khi người quản trị bấm nút. Trang này phải có đăng nhập và chống CSRF.
c = pgw.connect_start("https://pay.example.com", site="https://shop.example", webhook_url="https://shop.example/webhook",
                      return_url="https://shop.example/admin/connected", platform="Tên ứng dụng của bạn",
                      scope="checkout:create payment:read payment:refund")
session["pgw"] = [c.state, c.verifier]   # phiên phải nằm ở máy chủ; cookie chỉ ký mà không mã hoá thì lộ verifier
return redirect(c.url)

# Ở /admin/connected, vẫn trong phiên đó.
state, verifier = session.pop("pgw", ["", ""])
if not state or not hmac.compare_digest(state.encode(), request.args.get("state", "").encode()):
    return "Hãy bấm Kết nối lại.", 400
k = pgw.connect_finish("https://pay.example.com", request.args["code"], verifier)
# Cất k["api_key"] và k["webhook_secret"] ở máy chủ. k["scopes"] là quyền người bán thực sự cho.
```

Ngắt kết nối: `pay.disconnect()`.

Ví dụ chạy được: `examples/python/app.py` trong mã nguồn. Phần chưa có hàm riêng thì gọi `pay.call("GET", "/api/v1/…")`; danh sách ở `docs/api/openapi.json`.

## Kiểm thử

```sh
python3 -m unittest discover -s sdk/python/tests   # chữ ký và OpenAPI
scripts/test-sdk.sh python                         # ứng dụng mẫu qua bộ kiểm thử chung, cần go
```
