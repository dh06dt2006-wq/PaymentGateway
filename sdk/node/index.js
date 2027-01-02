'use strict';
// SDK máy chủ cho PaymentGateway. Không dùng thư viện ngoài. API key không được nằm trong trình duyệt hay ứng dụng.
const crypto = require('node:crypto');

/** Core từ chối, hoặc không gọi được core. */
class PaymentGatewayError extends Error {
  constructor(message, status = 0, code = '', options) {
    super(message, options);
    this.name = 'PaymentGatewayError';
    this.status = status; // mã HTTP; 0 là không nhận được câu trả lời
    this.code = code; // mã cố định của core, ví dụ amount_out_of_range
  }

  /** Không rõ core đã nhận hay chưa, hoặc core đang lỗi: gửi lại nguyên yêu cầu là an toàn. */
  get isTemporary() {
    return this.status === 0 || this.status === 429 || this.status >= 500;
  }
}

/** Webhook không phải do core gửi, đã bị sửa hoặc quá cũ. Hãy trả 401 và không đọc nội dung. */
class SignatureError extends Error {
  constructor(message) {
    super(message);
    this.name = 'SignatureError';
  }
}

const sha256 = (s) => crypto.createHash('sha256').update(s);
const hmac = (key, s) => crypto.createHmac('sha256', key).update(s);

function checkCore(core, allowHttp) {
  const m = /^(https?):\/\/(\[[0-9a-fA-F:]+\]|[A-Za-z0-9.-]+)(:\d+)?\/?$/.exec(core);
  if (!m) throw new TypeError('địa chỉ core phải có dạng https://tên-miền, không có đường dẫn phía sau');
  // Đi http thì người ngồi giữa sửa được câu trả lời "đã trả tiền".
  if (m[1] === 'http' && !allowHttp && !['localhost', '127.0.0.1', '[::1]'].includes(m[2])) throw new TypeError('địa chỉ core phải dùng https');
  return core.replace(/\/$/, '');
}

async function viaFetch(method, url, headers, body) {
  const r = await fetch(url, { method, headers, body: body || undefined, redirect: 'manual', signal: AbortSignal.timeout(20_000) });
  return { status: r.status, body: await r.text() };
}

/** Gửi rồi đọc câu trả lời JSON. */
async function exchange(send, method, url, headers, body) {
  let res;
  try {
    res = await send(method, url, headers, body);
  } catch (e) {
    throw new PaymentGatewayError(`không gọi được PaymentGateway: ${e.message}`, 0, '', { cause: e });
  }
  let json;
  try {
    json = JSON.parse(res.body);
  } catch {
    json = null;
  }
  const ok = res.status >= 200 && res.status < 300;
  if (ok && json !== null && typeof json === 'object') return json;
  throw new PaymentGatewayError(json?.error?.message ?? `PaymentGateway trả mã ${res.status}`, ok ? 0 : res.status, json?.error?.code ?? '');
}

function sign(apiKey, timestamp, nonce, method, uri, body) {
  return hmac(apiKey, ['v1', timestamp, nonce, method, uri, sha256(body).digest('hex')].join('\n')).digest('hex');
}

class Client {
  #core;
  #apiKey;
  #keyId;
  #send;

  /**
   * core chỉ gồm https://tên-miền; apiKey dạng pgs_…
   * options.send thay cách gửi: phải kiểm tra chứng chỉ, không đi theo redirect, và ném lỗi khi không nhận được câu trả lời.
   * options.allowHttp chỉ dùng khi core nằm trong mạng riêng của bạn.
   */
  constructor(core, apiKey, { send = viaFetch, allowHttp = false } = {}) {
    this.#core = checkCore(core, allowHttp);
    const m = /^pgs_([A-Za-z0-9]+)_[\x21-\x7e]+$/.exec(apiKey);
    if (!m) throw new TypeError('API key phải có dạng pgs_…, tạo ở tab API key');
    this.#apiKey = apiKey;
    this.#keyId = m[1];
    this.#send = send;
  }

  /** Gọi một địa chỉ bất kỳ của API. uri gồm cả query, ví dụ /api/v1/payments?limit=5. */
  async call(method, uri, data) {
    const body = data === undefined ? '' : JSON.stringify(data);
    const timestamp = String(Math.floor(Date.now() / 1000));
    const nonce = crypto.randomBytes(16).toString('hex'); // mới cho mỗi lần gửi, kể cả gửi lại
    const headers = {
      Accept: 'application/json',
      'X-Key-Id': this.#keyId,
      'X-Timestamp': timestamp,
      'X-Nonce': nonce,
      'X-Signature': sign(this.#apiKey, timestamp, nonce, method, uri, body),
    };
    if (body) headers['Content-Type'] = 'application/json';
    return exchange(this.#send, method, this.#core + uri, headers, body);
  }

  /** Chỉ dùng cho yêu cầu có request_id: gửi lại không làm hai lần. */
  async #twice(uri, data) {
    try {
      return await this.call('POST', uri, data);
    } catch (e) {
      if (!e.isTemporary || e.status === 429) throw e;
      return this.call('POST', uri, data);
    }
  }

  /** Tạo thanh toán. Mất câu trả lời thì tự gửi lại một lần; cùng request_id nên không sinh hai thanh toán. */
  createPayment(payment) {
    return this.#twice('/api/v1/payments', payment);
  }

  getPayment(id) {
    return this.call('GET', `/api/v1/payments/${encodeURIComponent(id)}`);
  }

  /**
   * Hoàn tiền cho khách qua cổng đã thu. status là pending thì chờ webhook refund.succeeded hoặc refund.failed, đừng tạo
   * lần hoàn khác. Lỗi có isTemporary thì gửi lại đúng request_id cũ, vì tiền có thể đã được hoàn.
   */
  createRefund(paymentId, refund) {
    return this.#twice(`/api/v1/payments/${encodeURIComponent(paymentId)}/refunds`, refund);
  }

  /** Các lần hoàn tiền của một thanh toán, cũ nhất trước. */
  async listRefunds(paymentId) {
    return (await this.call('GET', `/api/v1/payments/${encodeURIComponent(paymentId)}/refunds`)).data;
  }

  /** Các kênh khách trả được. */
  async listChannels() {
    return (await this.call('GET', '/api/v1/channels')).data;
  }

  /** Số credit khách sẽ nhận cho một số tiền. */
  quoteCredit(amount, currency) {
    return this.call('POST', '/api/v1/credit_quotes', { amount, currency });
  }

  /** Báo đã cộng credit cho khách. */
  ackCredit(id) {
    return this.call('POST', `/api/v1/payments/${encodeURIComponent(id)}/credit_ack`);
  }

  /** Ngắt website này. Key hết hiệu lực ngay; chỉ dùng với key nhận qua nút Kết nối. */
  async disconnect() {
    await this.call('DELETE', '/api/v1/connection');
  }
}

/** Chỉ giao hàng khi hàm này đúng. payment phải lấy từ getPayment, đừng lấy từ webhook hay từ URL khách quay về. */
function isPaid(payment, requestId, amount, currency) {
  return payment.status === 'paid' && payment.request_id === requestId && payment.currency === currency && payment.amount === amount && payment.paid_amount === amount;
}

const TOLERANCE = 300;

/** Kiểm tra chữ ký rồi mới đọc nội dung. body là nguyên văn nội dung nhận được (chuỗi hoặc Buffer), chưa qua JSON. */
function parseWebhook(header, body, secret, now = Date.now() / 1000) {
  if (!secret) throw new SignatureError('chưa đặt khoá webhook'); // HMAC với khoá rỗng thì ai cũng ký được
  if (typeof body !== 'string' && !(body instanceof Uint8Array)) {
    throw new TypeError('body phải là nguyên văn nội dung nhận được; với Express hãy dùng express.raw() cho đường dẫn webhook');
  }
  const parts = String(header ?? '').split(',').map((p) => [p.slice(0, p.indexOf('=')), p.slice(p.indexOf('=') + 1)]);
  const timestamp = parts.findLast(([k]) => k === 't')?.[1] ?? '';
  if (!/^\d{1,12}$/.test(timestamp) || Math.abs(now - Number(timestamp)) > TOLERANCE) throw new SignatureError('webhook quá cũ hoặc thiếu thời điểm ký');
  const want = Buffer.from(hmac(secret, `${timestamp}.`).update(body).digest('hex'));
  // Đang đổi khoá thì có hai phần v1; một phần khớp là đủ.
  const matches = ([k, v]) => k === 'v1' && Buffer.byteLength(v) === want.length && crypto.timingSafeEqual(Buffer.from(v), want);
  if (!parts.some(matches)) throw new SignatureError('chữ ký webhook không đúng');
  let event;
  try {
    event = JSON.parse(typeof body === 'string' ? body : Buffer.from(body).toString('utf8'));
  } catch {
    event = null;
  }
  if (typeof event?.type !== 'string' || !event.data || typeof event.data !== 'object') throw new SignatureError('webhook không đúng khuôn dạng');
  return event;
}

/** Tiền tệ core nhận, và số chữ số lẻ. */
const DECIMALS = Object.freeze({ VND: 0, USD: 2 });

function decimals(currency) {
  if (!Object.hasOwn(DECIMALS, currency)) throw new RangeError(`chưa hỗ trợ tiền tệ ${currency}`);
  return DECIMALS[currency];
}

/** "12.34" USD thành 1234. Nhận chuỗi chứ không nhận số thực: 19.99 * 100 ra 1998.9999. */
function toMinor(amount, currency) {
  const n = decimals(currency);
  const m = typeof amount === 'string' && /^(\d{1,14})(?:\.(\d+))?$/.exec(amount);
  if (!m) throw new RangeError(`số tiền không hợp lệ, cần chuỗi như "12.34": ${amount}`);
  const fraction = (m[2] ?? '').replace(/0+$/, '');
  if (fraction.length > n) throw new RangeError(`${currency} không có phần lẻ như ${amount}`); // làm tròn hộ là thu sai tiền mà không ai biết
  const minor = Number(m[1] + fraction.padEnd(n, '0'));
  if (!Number.isSafeInteger(minor)) throw new RangeError(`số tiền quá lớn: ${amount}`);
  return minor;
}

/** 1234 USD thành "12.34". */
function toDecimal(minor, currency) {
  const n = decimals(currency);
  if (n === 0) return String(minor);
  const s = String(minor).padStart(n + 1, '0');
  return `${s.slice(0, -n)}.${s.slice(-n)}`;
}

/**
 * Nút Kết nối, bước 1. Cất state và verifier ở máy chủ, gắn với phiên của người đang bấm, rồi chuyển trình duyệt tới url.
 * site gồm site, webhook_url, return_url (ba địa chỉ cùng tên miền); có thể thêm name, platform, scope.
 */
function connectStart(core, site, { allowHttp = false } = {}) {
  const random = () => crypto.randomBytes(32).toString('hex');
  const [verifier, state] = [random(), random()];
  const query = new URLSearchParams({ ...site, state, challenge: sha256(verifier).digest('base64url') });
  return { url: `${checkCore(core, allowHttp)}/connect?${query}`, state, verifier };
}

/**
 * Bước 2, khi người đó quay về return_url. Phải tự so state trên URL với state đã cất trước khi gọi hàm này.
 * Lỗi nghĩa là mã sai, đã dùng hoặc hết hạn: bắt đầu lại từ connectStart.
 */
function connectFinish(core, code, verifier, { send = viaFetch, allowHttp = false } = {}) {
  const headers = { Accept: 'application/json', 'Content-Type': 'application/json' };
  return exchange(send, 'POST', `${checkCore(core, allowHttp)}/connect/token`, headers, JSON.stringify({ code, verifier }));
}

module.exports = { Client, PaymentGatewayError, SignatureError, sign, isPaid, parseWebhook, DECIMALS, toMinor, toDecimal, connectStart, connectFinish };
