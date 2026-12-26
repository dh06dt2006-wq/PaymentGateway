"""Ký yêu cầu và kiểm tra webhook của PaymentGateway. Chỉ dùng thư viện chuẩn."""
import hashlib
import hmac
import json
import secrets
import time
import urllib.request


class PaymentGateway:
    def __init__(self, core, api_key, webhook_secret):
        self.core, self.api_key, self.webhook_secret = core.rstrip("/"), api_key, webhook_secret

    def sign(self, timestamp, nonce, method, uri, body: bytes) -> str:
        text = "\n".join(["v1", timestamp, nonce, method, uri, hashlib.sha256(body).hexdigest()])
        return hmac.new(self.api_key.encode(), text.encode(), hashlib.sha256).hexdigest()

    def call(self, method, uri, data=None):
        """uri gồm cả query, ví dụ /api/v1/payments?limit=5. Lỗi thì ném ngoại lệ."""
        body = b"" if data is None else json.dumps(data).encode()
        timestamp, nonce = str(int(time.time())), secrets.token_hex(16)
        req = urllib.request.Request(self.core + uri, data=body or None, method=method, headers={
            "Content-Type": "application/json",
            "X-Key-Id": self.api_key.split("_")[1],
            "X-Timestamp": timestamp,
            "X-Nonce": nonce,
            "X-Signature": self.sign(timestamp, nonce, method, uri, body),
        })
        with urllib.request.urlopen(req, timeout=40) as res:
            return json.load(res)

    def verify(self, header: str, body: bytes, now=None) -> bool:
        """header là X-Signature, body là nguyên văn nội dung nhận được, chưa đọc JSON."""
        parts = [p.partition("=")[::2] for p in (header or "").split(",")]
        timestamp = next((v for k, v in parts if k == "t"), "")
        if not timestamp.isascii() or not timestamp.isdigit() or abs((now or time.time()) - int(timestamp)) > 300:
            return False
        want = hmac.new(self.webhook_secret.encode(), timestamp.encode() + b"." + body, hashlib.sha256).hexdigest()
        # Đang đổi khoá thì có hai phần v1; một phần khớp là đủ.
        return any(k == "v1" and hmac.compare_digest(v.encode(), want.encode()) for k, v in parts)
