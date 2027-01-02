// Chỉ để tsc kiểm tra index.d.ts dùng được như tài liệu viết; không chạy.
import { Client, connectFinish, connectStart, isPaid, parseWebhook, PaymentGatewayError, toMinor, type Payment, type Refund } from '../index.js';

export async function sample(raw: Buffer): Promise<string | undefined> {
  const pay = new Client('https://pay.example.com', 'pgs_A_b', { allowHttp: false });
  const p: Payment = await pay.createPayment({ request_id: 'order-1', amount: toMinor('1', 'VND'), currency: 'VND', credit: {} });
  const event = parseWebhook<Payment>(undefined, raw, 'whsec_x');
  if (event.type === 'payment.paid' && isPaid(await pay.getPayment(event.data.id), 'order-1', 1, 'VND')) return p.checkout_url;
  const r: Refund = await pay.createRefund(p.id, { request_id: 'f', amount: 1 });
  const c = connectStart('https://a.com', { site: 'https://s', webhook_url: 'https://s/w', return_url: 'https://s/r' });
  const key: string = (await connectFinish('https://a.com', 'code', c.verifier)).api_key;
  try {
    await pay.disconnect();
  } catch (e) {
    if (e instanceof PaymentGatewayError && e.isTemporary) return e.code;
  }
  // @ts-expect-error số tiền phải là số nguyên, không phải chuỗi
  await pay.createPayment({ request_id: 'x', amount: '1', currency: 'VND' });
  // @ts-expect-error core chỉ nhận VND và USD
  toMinor('1', 'JPY');
  return r.status + key;
}
