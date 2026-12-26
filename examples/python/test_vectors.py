"""python3 test_vectors.py: hàm ký và hàm kiểm tra chữ ký phải khớp bộ mẫu chung."""
import json
import pathlib

from paymentgateway import PaymentGateway

v = json.loads((pathlib.Path(__file__).parents[2] / "docs/api/vectors.json").read_text(encoding="utf-8"))
for r in v["requests"]:
    got = PaymentGateway("", r["key"], "").sign(r["timestamp"], r["nonce"], r["method"], r["uri"], r["body"].encode())
    assert got == r["signature"], r["name"]
for w in v["webhooks"]:
    assert PaymentGateway("", "", w["secret"]).verify(w["header"], w["body"].encode(), w["now"]) == w["valid"], w["name"]
print("đạt", len(v["requests"]) + len(v["webhooks"]), "mẫu")
