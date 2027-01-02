'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const http = require('node:http');
const fs = require('node:fs');
const path = require('node:path');
const sdk = require('../index.js');

const docs = (f) => JSON.parse(fs.readFileSync(path.join(__dirname, '../../../docs/api', f), 'utf8'));
const { requests, webhooks } = docs('vectors.json');
const api = docs('openapi.json');
const KEY = 'pgs_ABC_bi-mat';

test('chữ ký khớp bộ mẫu chung', () => {
  for (const r of requests) assert.equal(sdk.sign(r.key, r.timestamp, r.nonce, r.method, r.uri, r.body), r.signature, r.name);
  for (const w of webhooks) {
    for (const body of [w.body, Buffer.from(w.body)]) {
      const parse = () => sdk.parseWebhook(w.header, body, w.secret, w.now);
      if (w.valid) assert.equal(typeof parse().type, 'string', w.name);
      else assert.throws(parse, sdk.SignatureError, w.name);
    }
  }
});

test('webhook phải đúng khoá, đúng dạng', () => {
  const signed = (body, secret) => {
    const t = Math.floor(Date.now() / 1000);
    return [`t=${t},v1=${crypto.createHmac('sha256', secret).update(`${t}.${body}`).digest('hex')}`, body, secret];
  };
  assert.equal(sdk.parseWebhook(...signed('{"type":"ping","data":{}}', 'k')).type, 'ping');
  assert.throws(() => sdk.parseWebhook(...signed('{}', '')), sdk.SignatureError);
  for (const body of ['khong-phai-json', '{}', 'null', '{"type":"a"}', '{"type":"a","data":null}', '{"type":1,"data":{}}', '{"type":"a","data":1}']) {
    assert.throws(() => sdk.parseWebhook(...signed(body, 'k')), { name: 'SignatureError' }, body);
  }
  assert.throws(() => sdk.parseWebhook(undefined, '{}', 'k'), sdk.SignatureError);
  assert.throws(() => sdk.parseWebhook('t=1,v1=x', { type: 'đã đọc JSON' }, 'k'), /express.raw/);
});

test('đổi số tiền không qua số thực', () => {
  for (const [s, cur, n] of [['100000', 'VND', 100000], ['100000.00', 'VND', 100000], ['12.34', 'USD', 1234], ['19.99', 'USD', 1999], ['12', 'USD', 1200], ['12.3', 'USD', 1230], ['0.05', 'USD', 5], ['1.50000', 'USD', 150]]) {
    assert.equal(sdk.toMinor(s, cur), n, `${s} ${cur}`);
  }
  for (const [s, cur] of [['1.5', 'VND'], ['1.234', 'USD'], ['-1', 'USD'], ['1e5', 'VND'], ['1,000', 'VND'], ['', 'VND'], ['1\n', 'VND'], ['1', 'JPY'], ['1', 'toString'], [19.99, 'USD'], ['99999999999999', 'USD']]) {
    assert.throws(() => sdk.toMinor(s, cur), RangeError, `${s} ${cur}`);
  }
  assert.equal(sdk.toDecimal(5, 'USD'), '0.05');
  assert.equal(sdk.toDecimal(1234, 'USD'), '12.34');
  assert.equal(sdk.toDecimal(100000, 'VND'), '100000');
});

test('từ chối địa chỉ core và key sai', () => {
  for (const u of ['http://pay.example.com', 'https://pay.example.com/x', 'pay.example.com', 'ftp://a', 'https://a@b.com', 'https://a.com\n']) assert.throws(() => new sdk.Client(u, KEY), TypeError, u);
  for (const k of ['', 'pgk_ABC_x', 'pgs_ABC', 'pgs_ABC_x\r\nX: y', undefined]) assert.throws(() => new sdk.Client('https://a.com', k), TypeError, k);
  for (const u of ['http://127.0.0.1:8080', 'http://localhost', 'http://[::1]:1']) new sdk.Client(u, KEY);
  new sdk.Client('http://core', KEY, { allowHttp: true });
});

/** Khách với câu trả lời dựng sẵn; seen ghi lại những gì đã gửi. */
function fake(...answers) {
  const seen = [];
  const client = new sdk.Client('https://a.com/', KEY, {
    send: async (method, url, headers, body) => {
      seen.push({ method, uri: url.slice('https://a.com'.length), headers, body });
      const a = answers.shift() ?? { status: 200, body: '{}' };
      if (a instanceof Error) throw a;
      return a;
    },
  });
  return { client, seen };
}

test('mỗi hàm gọi đúng một địa chỉ có trong OpenAPI', async () => {
  const { client, seen } = fake();
  await client.createPayment({ request_id: 'a', amount: 1, currency: 'VND', description: 'Đơn/1' });
  await client.getPayment('pay_1');
  await client.listChannels();
  await client.quoteCredit(1, 'VND');
  await client.ackCredit('pay_1');
  await client.createRefund('pay_1', { request_id: 'f', amount: 1 });
  await client.listRefunds('pay_1');
  await client.disconnect();
  assert.equal(seen.length, 8);
  for (const { method, uri, headers: h, body } of seen) {
    assert.ok(api.paths[uri.replace('pay_1', '{id}')]?.[method.toLowerCase()], `${method} ${uri} không có trong openapi.json`);
    assert.equal(h['X-Signature'], sdk.sign(KEY, h['X-Timestamp'], h['X-Nonce'], method, uri, body));
    assert.equal(h['X-Key-Id'], 'ABC');
  }
  assert.match(seen[0].body, /"Đơn\/1"/);
  await client.getPayment('../x?y');
  assert.equal(seen[8].uri, '/api/v1/payments/..%2Fx%3Fy');
});

test('mất câu trả lời thì gửi lại đúng một lần', async () => {
  let f = fake(new Error('đứt'), { status: 201, body: '{"id":"p"}' });
  assert.equal((await f.client.createPayment({ request_id: 'a' })).id, 'p');
  assert.equal(f.seen[0].body, f.seen[1].body);
  assert.notEqual(f.seen[0].headers['X-Nonce'], f.seen[1].headers['X-Nonce']);
  f = fake({ status: 502, body: '' }, { status: 200, body: '{"id":"f"}' });
  assert.equal((await f.client.createRefund('p', { request_id: 'f' })).id, 'f');
  for (const [status, times] of [[400, 1], [409, 1], [429, 1], [500, 2]]) {
    const a = { status, body: '{"error":{"code":"x","message":"m"}}' };
    const g = fake(a, a);
    await assert.rejects(g.client.createPayment({}), (e) => e instanceof sdk.PaymentGatewayError && e.status === status && e.code === 'x' && e.message === 'm' && e.isTemporary === (status === 429 || status === 500));
    assert.equal(g.seen.length, times, `lỗi ${status}`);
  }
  for (const a of [{ status: 302, body: '' }, { status: 200, body: '<html>' }, { status: 200, body: 'null' }, { status: 200, body: '1' }]) await assert.rejects(fake(a).client.getPayment('a'), sdk.PaymentGatewayError);
});

test('gửi thật bằng fetch, không đi theo redirect', async (t) => {
  const seen = [];
  const server = http.createServer((q, r) => {
    seen.push(q.url);
    if (q.url.endsWith('/di')) return r.writeHead(302, { Location: '/api/v1/payments/toi' }).end();
    r.end('{"data":[1]}');
  });
  await new Promise((ok) => server.listen(0, '127.0.0.1', ok));
  t.after(() => server.close());
  const client = new sdk.Client(`http://127.0.0.1:${server.address().port}`, KEY);
  assert.deepEqual(await client.listChannels(), [1]);
  assert.deepEqual(await client.quoteCredit(1, 'VND'), { data: [1] });
  await assert.rejects(client.getPayment('di'), { status: 302 });
  assert.equal(seen.length, 3);
});

test('nút Kết nối', async () => {
  const site = { site: 'https://shop.example', webhook_url: 'https://shop.example/?a=1&b=2', return_url: 'https://shop.example/về', scope: 'checkout:create payment:read' };
  const c = sdk.connectStart('https://a.com/', site);
  const q = new URL(c.url).searchParams;
  assert.ok(c.url.startsWith('https://a.com/connect?') && !c.url.includes(c.verifier));
  assert.equal(q.get('state'), c.state);
  assert.equal(q.get('webhook_url'), site.webhook_url);
  assert.equal(q.get('challenge'), crypto.createHash('sha256').update(c.verifier).digest('base64url'));
  for (const p of api.paths['/connect'].get.parameters) assert.ok(!p.required || q.has(p.name), `thiếu tham số ${p.name}`);
  assert.throws(() => sdk.connectStart('http://a.com', site), TypeError);
  let sent;
  const send = async (...a) => ((sent = a), { status: 200, body: '{"api_key":"pgs_A_b"}' });
  assert.equal((await sdk.connectFinish('https://a.com', 'pgc_1', 'v', { send })).api_key, 'pgs_A_b');
  assert.deepEqual([sent[0], sent[1], JSON.parse(sent[3])], ['POST', 'https://a.com/connect/token', { code: 'pgc_1', verifier: 'v' }]);
  assert.throws(() => sdk.connectFinish('http://a.com', 'x', 'v'), TypeError);
});

test('isPaid so đủ năm thứ', () => {
  const paid = { status: 'paid', request_id: 'r', amount: 5, paid_amount: 5, currency: 'VND' };
  assert.ok(sdk.isPaid(paid, 'r', 5, 'VND'));
  for (const [k, bad] of Object.entries({ status: 'review', request_id: 'x', amount: 6, paid_amount: 4, currency: 'USD' })) assert.ok(!sdk.isPaid({ ...paid, [k]: bad }, 'r', 5, 'VND'), k);
});

test('index.d.ts khớp code và OpenAPI', () => {
  const dts = fs.readFileSync(path.join(__dirname, '../index.d.ts'), 'utf8');
  const exported = [...dts.matchAll(/^export (?:class|function|const) (\w+)/gm)].map((m) => m[1]).sort();
  assert.deepEqual(exported, Object.keys(sdk).sort());
  for (const name of ['PaymentRequest', 'Payment', 'RefundRequest', 'Refund', 'Dispute', 'Channel']) {
    const body = new RegExp(`^export interface ${name} \\{\\n([\\s\\S]*?)^\\}`, 'm').exec(dts)[1];
    const fields = Object.fromEntries([...body.matchAll(/^ {2}(\w+)(\??):/gm)].map((m) => [m[1], m[2] === '']));
    const schema = api.components.schemas[name];
    assert.deepEqual(fields, Object.fromEntries(Object.keys(schema.properties).map((k) => [k, schema.required.includes(k)])), name);
  }
});
