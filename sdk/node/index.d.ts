// Kiểu dữ liệu theo docs/api/openapi.json. Trường mới có thể xuất hiện, hãy bỏ qua trường chưa biết.
export type Currency = 'VND' | 'USD';

export interface PaymentRequest {
  /** Theo mã đơn: gửi lại cùng mã vẫn là một thanh toán. */
  request_id: string;
  /** Đơn vị nhỏ nhất: đồng với VND, cent với USD. */
  amount: number;
  currency: Currency;
  account_ref?: string;
  description?: string;
  return_url?: string;
  channel?: string;
  flow?: 'hosted' | 'direct';
  card_id?: string;
  /** {} để tính theo quy tắc đã đặt. */
  credit?: { amount?: number; unit?: string };
  /** Giây. */
  expires_in?: number;
  /** Địa chỉ của khách, khi bạn tự dựng giao diện. */
  client_ip?: string;
}

export interface Dispute {
  id: string;
  transaction_ref: string;
  status: 'inquiry' | 'open' | 'won' | 'lost' | 'closed';
  amount: number;
  currency: string;
  reason: string;
  respond_by: string | null;
  credit_change?: number;
  created_at: string;
}

export interface Payment {
  id: string;
  request_id: string;
  status: 'pending' | 'paid' | 'failed' | 'expired' | 'review';
  flow: 'hosted' | 'direct' | 'card';
  amount: number;
  currency: string;
  paid_amount: number | null;
  account_ref?: string;
  description: string;
  credit: { amount: number; unit: string } | null;
  credit_acked_at?: string;
  /** Tổng credit phải thu lại vì tiền đã trả lại khách. */
  credit_returned?: number;
  checkout_url?: string;
  /** Chỉ có với flow direct: chuyển khách tới url, hoặc hiện mã QR. */
  next_action?: Record<string, unknown> | null;
  link_id?: string;
  channel?: string;
  transaction_ref?: string;
  provider_txn_id?: string;
  duplicate_amount?: number;
  refunded_amount?: number;
  disputes?: Dispute[];
  failure_reason?: string;
  card_id?: string;
  autopay_id?: string;
  created_at: string;
  expires_at: string;
  paid_at: string | null;
}

export interface RefundRequest {
  /** Mã của lần hoàn, ghi vào database trước khi gọi. */
  request_id: string;
  amount: number;
  reason?: string;
  transaction_ref?: string;
}

export interface Refund {
  id: string;
  request_id: string;
  payment_id: string;
  payment_request_id: string;
  transaction_ref: string;
  status: 'pending' | 'succeeded' | 'failed';
  amount: number;
  currency: string;
  reason: string;
  origin: 'app' | 'gateway' | 'manual';
  credit_change?: number;
  failure_reason?: string;
  provider_refund_id?: string;
  created_at: string;
  finished_at: string | null;
}

export interface Channel {
  code: string;
  provider: string;
  name: string;
  currency: string;
  min_amount: number;
  max_amount: number;
}

export interface WebhookEvent<T = Record<string, unknown>> {
  event_id: string;
  type: string;
  created_at: string;
  data: T;
}

export type Send = (method: string, url: string, headers: Record<string, string>, body: string) => Promise<{ status: number; body: string }>;

export interface ClientOptions {
  /** Thay cách gửi. Phải kiểm tra chứng chỉ, không đi theo redirect, và ném lỗi khi không nhận được câu trả lời. */
  send?: Send;
  /** Chỉ khi core nằm trong mạng riêng của bạn. */
  allowHttp?: boolean;
}

export class PaymentGatewayError extends Error {
  /** Mã HTTP; 0 là không nhận được câu trả lời. */
  readonly status: number;
  /** Mã cố định của core, ví dụ amount_out_of_range. */
  readonly code: string;
  /** Gửi lại nguyên yêu cầu là an toàn. */
  readonly isTemporary: boolean;
}

export class SignatureError extends Error {}

export class Client {
  constructor(core: string, apiKey: string, options?: ClientOptions);
  call(method: string, uri: string, data?: unknown): Promise<Record<string, unknown>>;
  createPayment(payment: PaymentRequest): Promise<Payment>;
  getPayment(id: string): Promise<Payment>;
  createRefund(paymentId: string, refund: RefundRequest): Promise<Refund>;
  listRefunds(paymentId: string): Promise<Refund[]>;
  listChannels(): Promise<Channel[]>;
  quoteCredit(amount: number, currency: Currency): Promise<Record<string, unknown>>;
  ackCredit(id: string): Promise<Payment>;
  disconnect(): Promise<void>;
}

export function sign(apiKey: string, timestamp: string, nonce: string, method: string, uri: string, body: string): string;
export function isPaid(payment: Payment, requestId: string, amount: number, currency: Currency): boolean;
export function parseWebhook<T = Record<string, unknown>>(header: string | undefined, body: string | Uint8Array, secret: string, now?: number): WebhookEvent<T>;
export const DECIMALS: Readonly<Record<Currency, number>>;
export function toMinor(amount: string, currency: Currency): number;
export function toDecimal(minor: number, currency: Currency): string;

export interface Site {
  site: string;
  webhook_url: string;
  return_url: string;
  name?: string;
  platform?: string;
  scope?: string;
}
export function connectStart(core: string, site: Site, options?: { allowHttp?: boolean }): { url: string; state: string; verifier: string };
export function connectFinish(core: string, code: string, verifier: string, options?: ClientOptions): Promise<{ api_key: string; webhook_secret: string; merchant: string; site: string; scopes: string[] }>;
