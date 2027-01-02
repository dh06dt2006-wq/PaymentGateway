# SDK Node cho PaymentGateway

Ký yêu cầu, tạo và xem thanh toán, hoàn tiền, kiểm tra webhook. Cần Node 18 trở lên, không kéo theo thư viện nào, có sẵn kiểu TypeScript. **Chỉ dùng ở máy chủ**: API key không được nằm trong trình duyệt hay ứng dụng.

## Cài

SDK chưa có trên npm. Tải `paymentgateway-node-….tgz` ở trang phát hành, cất vào `vendor/` của dự án, rồi:

```sh
npm install ./vendor/paymentgateway-node-1.0.0.tgz
```

Đừng cài theo tên từ npm: gói trùng tên ở đó, nếu có, không phải của dự án này.

## Tạo thanh toán

```js
import { Client, toMinor } from '@paymentgateway/sdk';

const pay = new Client('https://pay.example.com', process.env.PAYMENTGATEWAY_API_KEY);

const p = await pay.createPayment({
  request_id: 'order-1042',          // theo mã đơn, gửi lại vẫn là một thanh toán
  amount: toMinor('100000', 'VND'),  // đơn vị nhỏ nhất, không dùng số thực
  currency: 'VND',
  return_url: 'https://shop.example/xong',
});
res.redirect(303, p.checkout_url);
```

Mất câu trả lời thì SDK tự gửi lại một lần. Vẫn lỗi thì ném `PaymentGatewayError`; `isTemporary` cho biết gửi lại sau có ích hay không.

## Nhận webhook

Cần **nguyên văn** nội dung nhận được. Với Express, dùng `express.raw()` cho riêng đường dẫn này, đặt trước `express.json()`:

```js
import { isPaid, parseWebhook, SignatureError } from '@paymentgateway/sdk';

app.post('/webhook', express.raw({ type: '*/*' }), async (req, res) => {
  let event;
  try {
    event = parseWebhook(req.get('X-Signature'), req.body, process.env.PAYMENTGATEWAY_WEBHOOK_SECRET);
  } catch (e) {
    return res.sendStatus(e instanceof SignatureError ? 401 : 500);
  }
  if (event.type === 'payment.paid') {
    const p = await pay.getPayment(event.data.id);     // luôn hỏi lại, đừng tin nội dung tin
    // Tìm đơn theo p.request_id, rồi:
    if (isPaid(p, 'order-1042', 100000, 'VND')) {
      // Đánh dấu đã trả bằng một câu lệnh chỉ thành công một lần:
      // UPDATE orders SET paid = true WHERE id = $1 AND paid = false
    }
  }
  res.sendStatus(200);
});
```

Lỗi khi xử lý thì trả mã 5xx, tin sẽ được gửi lại.

## Hoàn tiền

```js
const r = await pay.createRefund(p.id, { request_id: 'order-1042-hoan-1', amount: 40000, reason: 'Trả hàng' });
```

Key phải được bật quyền hoàn tiền và có hạn mức mỗi ngày. `status` là `pending` khi cổng chưa trả lời; khi đó chờ webhook `refund.succeeded` hay `refund.failed`. Lỗi có `isTemporary` thì gửi lại **đúng `request_id` cũ**, vì tiền có thể đã được hoàn.

## Nút Kết nối

Để người bán không phải chép khoá:

```js
import { connectStart, connectFinish } from '@paymentgateway/sdk';
import { timingSafeEqual } from 'node:crypto';

// Khi người quản trị bấm nút. Trang này phải có đăng nhập và chống CSRF.
const c = connectStart('https://pay.example.com', {
  site: 'https://shop.example', webhook_url: 'https://shop.example/webhook', return_url: 'https://shop.example/admin/connected',
  platform: 'Tên ứng dụng của bạn', scope: 'checkout:create payment:read payment:refund',
});
req.session.pgw = c;
res.redirect(303, c.url);

// Ở /admin/connected, vẫn trong phiên đó.
const c = req.session.pgw;
delete req.session.pgw;
const state = Buffer.from(String(req.query.state));
if (!c || state.length !== c.state.length || !timingSafeEqual(state, Buffer.from(c.state))) return res.status(400).send('Hãy bấm Kết nối lại.');
const k = await connectFinish('https://pay.example.com', String(req.query.code), c.verifier);
// Cất k.api_key và k.webhook_secret ở máy chủ. k.scopes là quyền người bán thực sự cho.
```

Ngắt kết nối: `await pay.disconnect()`.

Ví dụ chạy được: `examples/node/app.js` trong mã nguồn. Phần chưa có hàm riêng thì gọi `pay.call('GET', '/api/v1/…')`; danh sách ở `docs/api/openapi.json`.

## Kiểm thử

```sh
cd sdk/node && npm ci && npm test   # chữ ký, OpenAPI, kiểu TypeScript; phải phủ 100% code
scripts/test-sdk.sh node            # ứng dụng mẫu qua bộ kiểm thử chung, cần go
```
