"""Cửa hàng mẫu nối với PaymentGateway. Chỉ dùng thư viện chuẩn, không phải code chạy thật.

    CORE_URL=http://127.0.0.1:18099 API_KEY=pgs_… WEBHOOK_SECRET=whsec_… python3 app.py

Hai đường dẫn /orders không có đăng nhập, chỉ để bộ kiểm thử điều khiển. Đừng mở chúng ra ngoài.
"""
import json
import os
import sqlite3
import threading
import urllib.error
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from paymentgateway import PaymentGateway

pay = PaymentGateway(os.environ["CORE_URL"], os.environ["API_KEY"], os.environ["WEBHOOK_SECRET"])
db = sqlite3.connect(":memory:", check_same_thread=False, isolation_level=None)
db.execute("CREATE TABLE orders (id TEXT PRIMARY KEY, amount INT, currency TEXT, paid INT DEFAULT 0, times_paid INT DEFAULT 0)")
lock = threading.Lock()


def query(sql, *args):
    with lock:
        cur = db.execute(sql, args)
        return cur.fetchall(), cur.rowcount


def checkout(order_id, amount, currency):
    query("INSERT OR IGNORE INTO orders (id, amount, currency) VALUES (?,?,?)", order_id, amount, currency)
    # request_id theo mã đơn: mất mạng rồi gọi lại vẫn là một thanh toán.
    p = pay.call("POST", "/api/v1/payments", {
        "request_id": "order-" + order_id, "amount": amount, "currency": currency, "description": "Đơn hàng " + order_id,
        **({"return_url": os.environ["RETURN_URL"]} if "RETURN_URL" in os.environ else {}),
    })
    return p["checkout_url"]


def on_webhook(event):
    if event["type"] != "payment.paid":
        return
    p = pay.call("GET", "/api/v1/payments/" + event["data"]["id"])  # không tin nội dung tin, hỏi lại core
    order_id = p["request_id"].removeprefix("order-")
    # So trạng thái, số tiền, tiền tệ và chỉ giao một lần, trong cùng một câu lệnh.
    if p["status"] == "paid":
        query("UPDATE orders SET paid=1, times_paid=times_paid+1 WHERE id=? AND amount=? AND currency=? AND amount=? AND paid=0",
              order_id, p["paid_amount"], p["currency"], p["amount"])


class Handler(BaseHTTPRequestHandler):
    def reply(self, status, data=None):
        body = json.dumps(data or {}).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        try:
            if self.path == "/webhook":
                if not pay.verify(self.headers.get("X-Signature"), body):
                    return self.reply(401)
                on_webhook(json.loads(body))
                return self.reply(200)
            if self.path == "/orders":
                o = json.loads(body)
                return self.reply(200, {"checkout_url": checkout(o["order_id"], o["amount"], o["currency"])})
        except (OSError, urllib.error.URLError, json.JSONDecodeError) as e:
            self.log_message("lỗi: %s", e)
            return self.reply(502)  # với webhook: core sẽ gửi lại
        self.reply(404)

    def do_GET(self):
        rows, _ = query("SELECT paid, times_paid FROM orders WHERE id=?", self.path.removeprefix("/orders/"))
        self.reply(200, {"paid": bool(rows[0][0]), "times_paid": rows[0][1]}) if rows else self.reply(404)


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(os.environ.get("PORT", "9000"))), Handler).serve_forever()
