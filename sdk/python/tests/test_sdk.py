"""python3 -m unittest discover -s sdk/python/tests"""
import base64
import hashlib
import hmac
import json
import pathlib
import sys
import threading
import time
import unittest
import urllib.parse
from http.server import BaseHTTPRequestHandler, HTTPServer

ROOT = pathlib.Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT / "sdk/python"))
import paymentgateway as sdk  # noqa: E402

VECTORS = json.loads((ROOT / "docs/api/vectors.json").read_text(encoding="utf-8"))
API = json.loads((ROOT / "docs/api/openapi.json").read_text(encoding="utf-8"))
KEY = "pgs_ABC_bi-mat"


class Fake:
    """Hàm gửi với câu trả lời dựng sẵn."""

    def __init__(self, *answers):
        self.answers, self.seen = list(answers), []

    def __call__(self, method, url, headers, body):
        self.seen.append((method, url[len("https://a.com"):], headers, body))
        a = self.answers.pop(0) if self.answers else (200, b'{"data":[]}')
        if isinstance(a, Exception):
            raise a
        return a


def client(*answers):
    f = Fake(*answers)
    return sdk.Client("https://a.com/", KEY, f), f.seen


class SDK(unittest.TestCase):
    def test_vectors(self):
        for r in VECTORS["requests"]:
            self.assertEqual(sdk.sign(r["key"], r["timestamp"], r["nonce"], r["method"], r["uri"], r["body"].encode()), r["signature"], r["name"])
        for w in VECTORS["webhooks"]:
            with self.subTest(w["name"]):
                args = (w["header"], w["body"].encode(), w["secret"], w["now"])
                if w["valid"]:
                    self.assertIsInstance(sdk.parse_webhook(*args)["type"], str)
                else:
                    self.assertRaises(sdk.SignatureError, sdk.parse_webhook, *args)

    def test_webhook_shape(self):
        def signed(body, secret="k"):
            t = str(int(time.time()))
            return f"t={t},v1=" + hmac.new(secret.encode(), f"{t}.".encode() + body, hashlib.sha256).hexdigest(), body, secret
        self.assertEqual(sdk.parse_webhook(*signed(b'{"type":"ping","data":{}}'))["type"], "ping")
        self.assertRaises(sdk.SignatureError, sdk.parse_webhook, *signed(b"{}", ""))
        for body in (b"khong-phai-json", b"{}", b"null", b'{"type":"a"}', b'{"type":1,"data":{}}', b'{"type":"a","data":1}', b"\xff"):
            self.assertRaises(sdk.SignatureError, sdk.parse_webhook, *signed(body))
        self.assertRaises(sdk.SignatureError, sdk.parse_webhook, None, b"{}", "k")
        self.assertRaises(sdk.SignatureError, sdk.parse_webhook, f"t={int(time.time())},v1=đ\udcff", b"{}", "k")

    def test_money(self):
        for s, cur, n in (("100000", "VND", 100000), ("100000.00", "VND", 100000), ("12.34", "USD", 1234), ("19.99", "USD", 1999), ("12", "USD", 1200), ("12.3", "USD", 1230), ("0.05", "USD", 5), ("1.50000", "USD", 150)):
            self.assertEqual(sdk.to_minor(s, cur), n)
        for s, cur in (("1.5", "VND"), ("1.234", "USD"), ("-1", "USD"), ("1e5", "VND"), ("1,000", "VND"), ("", "VND"), ("1\n", "VND"), ("١", "VND"), ("1", "JPY"), (19.99, "USD")):
            self.assertRaises(ValueError, sdk.to_minor, s, cur)
        self.assertEqual([sdk.to_decimal(5, "USD"), sdk.to_decimal(1234, "USD"), sdk.to_decimal(100000, "VND")], ["0.05", "12.34", "100000"])

    def test_bad_core_and_key(self):
        for u in ("http://pay.example.com", "https://pay.example.com/x", "pay.example.com", "ftp://a", "https://a@b.com", "https://a.com\n"):
            self.assertRaises(ValueError, sdk.Client, u, KEY)
        for k in ("", "pgk_ABC_x", "pgs_ABC", "pgs_ABC_x\r\nX: y"):
            self.assertRaises(ValueError, sdk.Client, "https://a.com", k)
        sdk.Client("http://127.0.0.1:8080", KEY)
        sdk.Client("http://core", KEY, allow_http=True)

    def test_every_call_is_in_openapi(self):
        c, seen = client()
        c.create_payment("a", 1, "VND", description="Đơn/1")
        c.get_payment("pay_1")
        c.list_channels()
        c.quote_credit(1, "VND")
        c.ack_credit("pay_1")
        c.create_refund("pay_1", "f", 1)
        c.list_refunds("pay_1")
        c.disconnect()
        self.assertEqual(len(seen), 8)
        for method, uri, h, body in seen:
            self.assertIn(method.lower(), API["paths"].get(uri.replace("pay_1", "{id}"), {}), uri)
            self.assertEqual(h["X-Signature"], sdk.sign(KEY, h["X-Timestamp"], h["X-Nonce"], method, uri, body))
            self.assertEqual(h["X-Key-Id"], "ABC")
        self.assertIn('"Đơn/1"'.encode(), seen[0][3])
        c.get_payment("../x?y")
        self.assertEqual(seen[8][1], "/api/v1/payments/..%2Fx%3Fy")

    def test_retry_once(self):
        c, seen = client(OSError("đứt"), (201, b'{"id":"p"}'))
        self.assertEqual(c.create_payment("a", 1, "VND")["id"], "p")
        self.assertEqual(seen[0][3], seen[1][3])
        self.assertNotEqual(seen[0][2]["X-Nonce"], seen[1][2]["X-Nonce"])
        c, seen = client((502, b""), (200, b'{"id":"f"}'))
        self.assertEqual(c.create_refund("p", "f", 1)["id"], "f")
        for status, times in ((400, 1), (409, 1), (429, 1), (500, 2)):
            a = (status, b'{"error":{"code":"x","message":"m"}}')
            c, seen = client(a, a)
            with self.assertRaises(sdk.Error) as e:
                c.create_payment("a", 1, "VND")
            e = e.exception
            self.assertEqual((e.status, e.code, str(e), e.is_temporary, len(seen)), (status, "x", "m", status in (429, 500), times))
        for a in ((302, b""), (200, b"<html>"), (200, b"[]"), (400, b'{"error":"x"}'), (400, b"[]")):
            self.assertRaises(sdk.Error, client(a)[0].get_payment, "a")

    def test_real_http_without_redirect(self):
        seen = []

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                seen.append(self.path)
                self.send_response(302 if self.path.endswith("/di") else 200)
                self.send_header("Location", "/api/v1/payments/toi")
                self.end_headers()
                self.wfile.write(b'{"data":[1]}')

            def log_message(self, *args):
                pass

        server = HTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        c = sdk.Client(f"http://127.0.0.1:{server.server_port}", KEY)
        self.assertEqual(c.list_channels(), [1])
        with self.assertRaises(sdk.Error) as e:
            c.get_payment("di")
        self.assertEqual((e.exception.status, len(seen)), (302, 2))

    def test_connect(self):
        site = dict(site="https://shop.example", webhook_url="https://shop.example/?a=1&b=2", return_url="https://shop.example/về", scope="checkout:create payment:read")
        c = sdk.connect_start("https://a.com/", **site)
        q = dict(urllib.parse.parse_qsl(urllib.parse.urlsplit(c.url).query))
        self.assertTrue(c.url.startswith("https://a.com/connect?") and c.verifier not in c.url)
        self.assertEqual({**site, "state": c.state}, {k: q[k] for k in (*site, "state")})
        self.assertEqual(base64.urlsafe_b64decode(q["challenge"] + "="), hashlib.sha256(c.verifier.encode()).digest())
        for p in API["paths"]["/connect"]["get"]["parameters"]:
            self.assertTrue(not p["required"] or p["name"] in q, p["name"])
        self.assertRaises(ValueError, sdk.connect_start, "http://a.com", **site)
        send = Fake((200, b'{"api_key":"pgs_A_b"}'))
        self.assertEqual(sdk.connect_finish("https://a.com", "pgc_1", "v", send)["api_key"], "pgs_A_b")
        method, uri, _, body = send.seen[0]
        self.assertEqual((method, uri, json.loads(body)), ("POST", "/connect/token", {"code": "pgc_1", "verifier": "v"}))

    def test_is_paid(self):
        paid = dict(status="paid", request_id="r", amount=5, paid_amount=5, currency="VND")
        self.assertTrue(sdk.is_paid(paid, "r", 5, "VND"))
        for k, bad in dict(status="review", request_id="x", amount=6, paid_amount=4, currency="USD").items():
            self.assertFalse(sdk.is_paid({**paid, k: bad}, "r", 5, "VND"), k)


if __name__ == "__main__":
    unittest.main()
