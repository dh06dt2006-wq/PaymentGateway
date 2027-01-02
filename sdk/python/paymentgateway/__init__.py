"""SDK máy chủ cho PaymentGateway. Chỉ dùng thư viện chuẩn. API key không được nằm trong ứng dụng hay trình duyệt."""
import base64
import hashlib
import hmac
import json
import re
import secrets
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Callable, Dict, List, NamedTuple, Optional, Tuple

__all__ = ["Client", "Error", "SignatureError", "Connection", "sign", "is_paid", "parse_webhook", "to_minor", "to_decimal",
           "connect_start", "connect_finish", "DECIMALS", "TOLERANCE"]

#: Hàm gửi: (method, url, headers, body) -> (mã HTTP, nội dung). Phải kiểm tra chứng chỉ, không đi theo redirect, và ném
#: ngoại lệ khi không nhận được câu trả lời.
Send = Callable[[str, str, Dict[str, str], bytes], Tuple[int, bytes]]


class Error(Exception):
    """Core từ chối, hoặc không gọi được core."""

    def __init__(self, message: str, status: int = 0, code: str = ""):
        super().__init__(message)
        self.status = status  #: mã HTTP; 0 là không nhận được câu trả lời
        self.code = code  #: mã cố định của core, ví dụ amount_out_of_range

    @property
    def is_temporary(self) -> bool:
        """Không rõ core đã nhận hay chưa, hoặc core đang lỗi: gửi lại nguyên yêu cầu là an toàn."""
        return self.status in (0, 429) or self.status >= 500


class SignatureError(Exception):
    """Webhook không phải do core gửi, đã bị sửa hoặc quá cũ. Hãy trả 401 và không đọc nội dung."""


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args: Any, **kwargs: Any) -> None:
        return None


_opener = urllib.request.build_opener(_NoRedirect)


def _urllib(method: str, url: str, headers: Dict[str, str], body: bytes) -> Tuple[int, bytes]:
    request = urllib.request.Request(url, data=body or None, method=method, headers=headers)
    try:
        with _opener.open(request, timeout=20) as r:
            return r.status, r.read()
    except urllib.error.HTTPError as e:
        with e:
            return e.code, e.read()


def _check_core(core: str, allow_http: bool) -> str:
    m = re.fullmatch(r"(https?)://(\[[0-9a-fA-F:]+\]|[A-Za-z0-9.-]+)(:[0-9]+)?/?", core)
    if not m:
        raise ValueError("địa chỉ core phải có dạng https://tên-miền, không có đường dẫn phía sau")
    # Đi http thì người ngồi giữa sửa được câu trả lời "đã trả tiền".
    if m[1] == "http" and not allow_http and m[2] not in ("localhost", "127.0.0.1", "[::1]"):
        raise ValueError("địa chỉ core phải dùng https")
    return core.rstrip("/")


def _exchange(send: Optional[Send], method: str, url: str, headers: Dict[str, str], body: bytes) -> Dict[str, Any]:
    try:
        status, text = (send or _urllib)(method, url, headers, body)
    except Exception as e:
        raise Error(f"không gọi được PaymentGateway: {e}") from e
    try:
        data = json.loads(text)
    except ValueError:
        data = None
    ok = 200 <= status < 300
    if ok and isinstance(data, dict):
        return data
    error = data.get("error") if isinstance(data, dict) else None
    error = error if isinstance(error, dict) else {}
    raise Error(error.get("message") or f"PaymentGateway trả mã {status}", 0 if ok else status, error.get("code") or "")


def sign(api_key: str, timestamp: str, nonce: str, method: str, uri: str, body: bytes) -> str:
    text = "\n".join(["v1", timestamp, nonce, method, uri, hashlib.sha256(body).hexdigest()])
    return hmac.new(api_key.encode(), text.encode(), hashlib.sha256).hexdigest()


def _segment(value: str) -> str:
    return urllib.parse.quote(value, safe="")


class Client:
    def __init__(self, core: str, api_key: str, send: Optional[Send] = None, allow_http: bool = False):
        """core chỉ gồm https://tên-miền; api_key dạng pgs_…; allow_http chỉ khi core nằm trong mạng riêng của bạn."""
        self._core = _check_core(core, allow_http)
        m = re.fullmatch(r"pgs_([A-Za-z0-9]+)_[\x21-\x7e]+", api_key)
        if not m:
            raise ValueError("API key phải có dạng pgs_…, tạo ở tab API key")
        self._key, self._key_id, self._send = api_key, m[1], send

    def call(self, method: str, uri: str, data: Optional[Dict[str, Any]] = None) -> Dict[str, Any]:
        """Gọi một địa chỉ bất kỳ của API. uri gồm cả query, ví dụ /api/v1/payments?limit=5."""
        body = b"" if data is None else json.dumps(data, ensure_ascii=False, separators=(",", ":")).encode()
        timestamp, nonce = str(int(time.time())), secrets.token_hex(16)  # nonce mới cho mỗi lần gửi, kể cả gửi lại
        headers = {"Accept": "application/json", "X-Key-Id": self._key_id, "X-Timestamp": timestamp, "X-Nonce": nonce,
                   "X-Signature": sign(self._key, timestamp, nonce, method, uri, body)}
        if body:
            headers["Content-Type"] = "application/json"
        return _exchange(self._send, method, self._core + uri, headers, body)

    def _twice(self, uri: str, data: Dict[str, Any]) -> Dict[str, Any]:
        """Chỉ dùng cho yêu cầu có request_id: gửi lại không làm hai lần."""
        try:
            return self.call("POST", uri, data)
        except Error as e:
            if not e.is_temporary or e.status == 429:
                raise
        return self.call("POST", uri, data)

    def create_payment(self, request_id: str, amount: int, currency: str, **more: Any) -> Dict[str, Any]:
        """Tạo thanh toán. amount theo đơn vị nhỏ nhất; more là các trường khác của PaymentRequest trong openapi.json.
        Mất câu trả lời thì tự gửi lại một lần; cùng request_id nên không sinh hai thanh toán."""
        return self._twice("/api/v1/payments", {"request_id": request_id, "amount": amount, "currency": currency, **more})

    def get_payment(self, payment_id: str) -> Dict[str, Any]:
        return self.call("GET", f"/api/v1/payments/{_segment(payment_id)}")

    def create_refund(self, payment_id: str, request_id: str, amount: int, reason: str = "", **more: Any) -> Dict[str, Any]:
        """Hoàn tiền cho khách qua cổng đã thu. status là pending thì chờ webhook refund.succeeded hoặc refund.failed, đừng
        tạo lần hoàn khác. Lỗi có is_temporary thì gửi lại đúng request_id cũ, vì tiền có thể đã được hoàn."""
        return self._twice(f"/api/v1/payments/{_segment(payment_id)}/refunds", {"request_id": request_id, "amount": amount, "reason": reason, **more})

    def list_refunds(self, payment_id: str) -> List[Dict[str, Any]]:
        """Các lần hoàn tiền của một thanh toán, cũ nhất trước."""
        return self.call("GET", f"/api/v1/payments/{_segment(payment_id)}/refunds")["data"]

    def list_channels(self) -> List[Dict[str, Any]]:
        """Các kênh khách trả được."""
        return self.call("GET", "/api/v1/channels")["data"]

    def quote_credit(self, amount: int, currency: str) -> Dict[str, Any]:
        """Số credit khách sẽ nhận cho một số tiền."""
        return self.call("POST", "/api/v1/credit_quotes", {"amount": amount, "currency": currency})

    def ack_credit(self, payment_id: str) -> Dict[str, Any]:
        """Báo đã cộng credit cho khách."""
        return self.call("POST", f"/api/v1/payments/{_segment(payment_id)}/credit_ack")

    def disconnect(self) -> None:
        """Ngắt website này. Key hết hiệu lực ngay; chỉ dùng với key nhận qua nút Kết nối."""
        self.call("DELETE", "/api/v1/connection")


def is_paid(payment: Dict[str, Any], request_id: str, amount: int, currency: str) -> bool:
    """Chỉ giao hàng khi hàm này đúng. payment phải lấy từ get_payment, đừng lấy từ webhook hay URL khách quay về."""
    return (payment.get("status") == "paid" and payment.get("request_id") == request_id and payment.get("currency") == currency
            and payment.get("amount") == amount and payment.get("paid_amount") == amount)


TOLERANCE = 300


def parse_webhook(header: Optional[str], body: bytes, secret: str, now: Optional[float] = None) -> Dict[str, Any]:
    """Kiểm tra chữ ký rồi mới đọc nội dung. header là X-Signature, body là nguyên văn nội dung nhận được, chưa đọc JSON."""
    if not secret:  # HMAC với khoá rỗng thì ai cũng ký được
        raise SignatureError("chưa đặt khoá webhook")
    parts = [p.partition("=")[::2] for p in (header or "").split(",")]
    timestamp = next((v for k, v in reversed(parts) if k == "t"), "")
    if not re.fullmatch(r"[0-9]{1,12}", timestamp) or abs((time.time() if now is None else now) - int(timestamp)) > TOLERANCE:
        raise SignatureError("webhook quá cũ hoặc thiếu thời điểm ký")
    want = hmac.new(secret.encode(), timestamp.encode() + b"." + body, hashlib.sha256).hexdigest().encode()
    # Đang đổi khoá thì có hai phần v1; một phần khớp là đủ.
    if not any(k == "v1" and hmac.compare_digest(v.encode("utf-8", "replace"), want) for k, v in parts):
        raise SignatureError("chữ ký webhook không đúng")
    try:
        event = json.loads(body)
    except ValueError:
        event = None
    if not isinstance(event, dict) or not isinstance(event.get("type"), str) or not isinstance(event.get("data"), dict):
        raise SignatureError("webhook không đúng khuôn dạng")
    return event


#: Tiền tệ core nhận, và số chữ số lẻ.
DECIMALS = {"VND": 0, "USD": 2}


def _decimals(currency: str) -> int:
    if currency not in DECIMALS:
        raise ValueError(f"chưa hỗ trợ tiền tệ {currency}")
    return DECIMALS[currency]


def to_minor(amount: str, currency: str) -> int:
    """"12.34" USD thành 1234. Nhận chuỗi chứ không nhận float: 19.99 * 100 ra 1998.9999. Decimal thì dùng str()."""
    n = _decimals(currency)
    m = re.fullmatch(r"([0-9]{1,14})(?:\.([0-9]+))?", amount) if isinstance(amount, str) else None
    if not m:
        raise ValueError(f'số tiền không hợp lệ, cần chuỗi như "12.34": {amount!r}')
    fraction = (m[2] or "").rstrip("0")
    if len(fraction) > n:  # làm tròn hộ là thu sai tiền mà không ai biết
        raise ValueError(f"{currency} không có phần lẻ như {amount}")
    return int(m[1] + fraction.ljust(n, "0"))


def to_decimal(minor: int, currency: str) -> str:
    """1234 USD thành "12.34"."""
    n = _decimals(currency)
    if n == 0:
        return str(minor)
    s = str(minor).rjust(n + 1, "0")
    return f"{s[:-n]}.{s[-n:]}"


class Connection(NamedTuple):
    url: str  #: chuyển trình duyệt tới đây
    state: str  #: cất ở máy chủ, gắn với phiên của người đang bấm
    verifier: str  #: cất ở máy chủ, không đưa ra trình duyệt


def connect_start(core: str, site: str, webhook_url: str, return_url: str, allow_http: bool = False, **more: str) -> Connection:
    """Nút Kết nối, bước 1. Ba địa chỉ phải cùng tên miền; more có thể gồm name, platform, scope."""
    verifier, state = secrets.token_hex(32), secrets.token_hex(32)
    challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
    query = {"site": site, "webhook_url": webhook_url, "return_url": return_url, **more, "state": state, "challenge": challenge}
    return Connection(f"{_check_core(core, allow_http)}/connect?{urllib.parse.urlencode(query)}", state, verifier)


def connect_finish(core: str, code: str, verifier: str, send: Optional[Send] = None, allow_http: bool = False) -> Dict[str, Any]:
    """Bước 2, khi người đó quay về return_url. Phải tự so state trên URL với state đã cất, bằng hmac.compare_digest, trước khi
    gọi hàm này. Trả api_key, webhook_secret, merchant, site, scopes. Lỗi thì bắt đầu lại từ connect_start."""
    headers = {"Accept": "application/json", "Content-Type": "application/json"}
    return _exchange(send, "POST", _check_core(core, allow_http) + "/connect/token", headers, json.dumps({"code": code, "verifier": verifier}).encode())
