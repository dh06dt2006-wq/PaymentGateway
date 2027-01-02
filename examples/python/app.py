"""Cửa hàng mẫu dùng SDK Python. Không phải code chạy thật.

    CORE_URL=http://127.0.0.1:18099 API_KEY=pgs_… WEBHOOK_SECRET=whsec_… python3 app.py

Hai đường dẫn /orders không có đăng nhập, chỉ để bộ kiểm thử điều khiển. Đừng mở chúng ra ngoài.
"""
import json
import os
import pathlib
import sqlite3
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[2] / "sdk/python"))  # cài bằng pip thì bỏ dòng này
from paymentgateway import Client, Error, SignatureError, is_paid, parse_webhook  # noqa: E402

pay = Client(os.environ["CORE_URL"], os.environ["API_KEY"])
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
    more = {"return_url": os.environ["RETURN_URL"]} if "RETURN_URL" in os.environ else {}
    return pay.create_payment("order-" + order_id, amount, currency, description="Đơn hàng " + order_id, **more)["checkout_url"]


def on_webhook(event):
    if event["type"] != "payment.paid":
        return
    p = pay.get_payment(event["data"]["id"])  # không tin nội dung tin, hỏi lại core
    order_id = p["request_id"].removeprefix("order-")
    rows, _ = query("SELECT amount, currency FROM orders WHERE id=?", order_id)
    if rows and is_paid(p, "order-" + order_id, *rows[0]):
        # Hai tin tới cùng lúc thì chỉ một tin thắng; đặt việc giao hàng trong cùng transaction với câu lệnh này.
        query("UPDATE orders SET paid=1, times_paid=times_paid+1 WHERE id=? AND paid=0", order_id)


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
                on_webhook(parse_webhook(self.headers.get("X-Signature"), body, os.environ["WEBHOOK_SECRET"]))
                return self.reply(200)
            if self.path == "/orders":
                o = json.loads(body)
                return self.reply(200, {"checkout_url": checkout(o["order_id"], o["amount"], o["currency"])})
        except SignatureError:
            return self.reply(401)
        except Error as e:
            self.log_message("lỗi: %s", e)
            return self.reply(502)  # với webhook: core sẽ gửi lại
        self.reply(404)

    def do_GET(self):
        rows, _ = query("SELECT paid, times_paid FROM orders WHERE id=?", self.path.removeprefix("/orders/"))
        self.reply(200, {"paid": bool(rows[0][0]), "times_paid": rows[0][1]}) if rows else self.reply(404)


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(os.environ.get("PORT", "9000"))), Handler).serve_forever()
