'use strict';
/*
 * Cửa hàng mẫu dùng SDK Node. Không phải code chạy thật.
 *
 *   CORE_URL=http://127.0.0.1:18099 API_KEY=pgs_… WEBHOOK_SECRET=whsec_… node examples/node/app.js
 *
 * Hai đường dẫn /orders không có đăng nhập, chỉ để bộ kiểm thử điều khiển. Đừng mở chúng ra ngoài.
 */
const http = require('node:http');
const { Client, isPaid, parseWebhook, PaymentGatewayError, SignatureError } = require('../../sdk/node'); // cài bằng npm thì là '@paymentgateway/sdk'

const pay = new Client(process.env.CORE_URL, process.env.API_KEY);
const orders = new Map(); // thay bằng database

async function checkout({ order_id, amount, currency }) {
  if (!orders.has(order_id)) orders.set(order_id, { amount, currency, paid: false, times_paid: 0 });
  // request_id theo mã đơn: mất mạng rồi gọi lại vẫn là một thanh toán.
  const p = await pay.createPayment({ request_id: `order-${order_id}`, amount, currency, description: `Đơn hàng ${order_id}` });
  return { checkout_url: p.checkout_url };
}

async function onWebhook(event) {
  if (event.type !== 'payment.paid') return;
  const p = await pay.getPayment(event.data.id); // không tin nội dung tin, hỏi lại core
  const order = orders.get(p.request_id.slice('order-'.length));
  if (!order || !isPaid(p, p.request_id, order.amount, order.currency)) return;
  // Hai tin tới cùng lúc thì chỉ một tin được giao hàng. Với database: UPDATE orders SET paid=true WHERE id=? AND paid=false,
  // và chỉ giao khi câu lệnh đổi đúng một dòng.
  if (order.paid) return;
  order.paid = true;
  order.times_paid++;
}

async function handle(req, body) {
  const path = decodeURIComponent(new URL(req.url, 'http://x').pathname);
  if (path === '/webhook') {
    await onWebhook(parseWebhook(req.headers['x-signature'], body, process.env.WEBHOOK_SECRET));
    return [200, {}];
  }
  if (path === '/orders') return [200, await checkout(JSON.parse(body))];
  const order = orders.get(path.slice('/orders/'.length));
  return order ? [200, { paid: order.paid, times_paid: order.times_paid }] : [404, {}];
}

http
  .createServer(async (req, res) => {
    const chunks = [];
    for await (const c of req) chunks.push(c);
    let status;
    let data;
    try {
      [status, data] = await handle(req, Buffer.concat(chunks)); // giữ nguyên văn nội dung để kiểm tra chữ ký
    } catch (e) {
      if (!(e instanceof PaymentGatewayError || e instanceof SignatureError)) console.error(e);
      [status, data] = [e instanceof SignatureError ? 401 : 502, {}]; // 502 với webhook: core sẽ gửi lại
    }
    res.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(data));
  })
  .listen(Number(process.env.PORT ?? 9000), '127.0.0.1');
