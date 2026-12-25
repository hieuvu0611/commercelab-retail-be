from __future__ import annotations

import argparse
import base64
import hashlib
import hmac
import json
import os
import shlex
import shutil
import subprocess
import sys
import time

from reliability_core import check, http_call
from reliability_profile import ENVIRONMENTS, refusal

PRODUCTS = 10_000
ORDERS = 1_000_000
BATCH = 100_000
HEAVY_USER_ORDERS = 5_000
MIN_FREE_GB = 5.5
P95_LIMIT_MS = 800.0

MONGO_SCRIPT = """
const base = db.catalog_products.findOne({_id: 'PROD-BALO-CITY'});
for (let start = 0; start < %d; start += 1000) {
  const products = [], skus = [];
  for (let i = start; i < start + 1000; i++) {
    const id = 'PROD-BULK-' + i;
    products.push({...base, _id: id, slug: 'bulk-product-' + i, name: 'Bulk Backpack ' + i, createdAt: new Date(Date.now() - i * 1000), publishedAt: new Date(Date.now() - i * 1000)});
    for (let v = 0; v < 3; v++) skus.push({_id: 'SKU-BULK-' + i + '-' + v, productId: id, attributes: {color: 'C' + v, capacity: '20 L'}, isActive: true, createdAt: new Date(), updatedAt: new Date()});
  }
  db.catalog_products.insertMany(products);
  db.catalog_sku_specs.insertMany(skus);
}
"""

CATALOG_SQL = f"""
INSERT INTO pricing.sku_prices (sku_id, product_id, sku_name, unit_price_vnd)
SELECT 'SKU-BULK-'||p||'-'||v, 'PROD-BULK-'||p, 'Bulk Backpack '||p, 100000 + v * 1000
FROM generate_series(0, {PRODUCTS - 1}) p, generate_series(0, 2) v ON CONFLICT DO NOTHING;
INSERT INTO inventory.stock_items (sku_id, on_hand)
SELECT 'SKU-BULK-'||p||'-'||v, 10 FROM generate_series(0, {PRODUCTS - 1}) p, generate_series(0, 2) v ON CONFLICT DO NOTHING;
"""


def orders_sql(first: int, last: int) -> str:
    return f"""
INSERT INTO orders.orders (order_id, user_id, quote_id, status, payment_status, subtotal_vnd, discount_vnd, shipping_fee_vnd, total_payable_vnd, created_at, updated_at, warehouse_id)
SELECT 'O-BULK-'||g, CASE WHEN g <= {HEAVY_USER_ORDERS} THEN 'usr-bulk-heavy' ELSE 'usr-bulk-'||(g % 50000) END, 'Q-BULK-'||g, 'FAILED_CLOSED', 'UNPAID',
  100000, 0, 30000, 130000, now() - g * interval '10 seconds', now() - g * interval '10 seconds', 'WH-HCM-01' FROM generate_series({first}, {last}) g;
INSERT INTO orders.order_items (order_id, sku_id, sku_name, quantity, unit_price_vnd, line_discount_vnd, allocated_unit_paid_vnd)
SELECT 'O-BULK-'||g, 'SKU-BULK-1-0', 'Bulk Backpack 1', 1, 100000, 0, 100000 FROM generate_series({first}, {last}) g;
"""


def token(secret: str, user: str, role: str) -> str:
    def part(value: dict) -> str:
        return base64.urlsafe_b64encode(json.dumps(value).encode()).decode().rstrip("=")

    claims = {"userId": user, "sub": user, "role": role, "roles": [role], "warehouseScopes": ["ALL"], "tokenType": "ACCESS", "exp": int(time.time()) + 3600}
    body = f"{part({'alg': 'HS256', 'typ': 'JWT'})}.{part(claims)}"
    signature = base64.urlsafe_b64encode(hmac.new(secret.encode(), body.encode(), hashlib.sha256).digest()).decode().rstrip("=")
    return f"{body}.{signature}"


def main() -> int:
    parser = argparse.ArgumentParser(description="Time list and search endpoints on a large catalogue and order history")
    parser.add_argument("--url", required=True)
    parser.add_argument("--compose", required=True)
    parser.add_argument("--jwt-secret", required=True)
    parser.add_argument("--measure-only", action="store_true", help="Time the endpoints on data seeded earlier")
    parser.add_argument("--docker-volume-path", required=True, help="Where Docker keeps its data, to stop before the disk fills")
    parser.add_argument("--environment", choices=ENVIRONMENTS, default=os.environ.get("RELIABILITY_ENVIRONMENT") or "local")
    options = parser.parse_args()
    reason = refusal(options.environment, options.url, "large-data")
    if reason:
        print(json.dumps({"scenario": "large-data", "status": "SKIPPED", "note": reason}))
        return 1
    compose = shlex.split(options.compose)

    def run(*arguments: str, stdin: str = "") -> str:
        return subprocess.run([*compose, "exec", "-T", *arguments], input=stdin, check=True, capture_output=True, text=True).stdout.strip()

    def sql(statement: str) -> str:
        return run("postgres", "psql", "-U", "postgres", "-d", "commerce_lab", "-v", "ON_ERROR_STOP=1", "-At", stdin=statement)

    if not options.measure_only:
        run("mongodb", "mongosh", "--quiet", "-u", "mongo_admin", "-p", "mongo_password", "--authenticationDatabase", "admin", "commerce_lab_doc", "--eval", MONGO_SCRIPT % PRODUCTS)
        sql(CATALOG_SQL)
        for first in range(1, ORDERS + 1, BATCH):
            if shutil.disk_usage(options.docker_volume_path).free < MIN_FREE_GB * 1e9:
                break
            sql(orders_sql(first, first + BATCH - 1))
        sql("ANALYZE orders.orders; ANALYZE orders.order_items; ANALYZE pricing.sku_prices; ANALYZE inventory.stock_items;")
    orders = int(sql("SELECT count(*) FROM orders.orders"))
    skus = int(sql("SELECT count(*) FROM pricing.sku_prices"))

    staff = token(options.jwt_secret, "usr-bulk-staff", "OPS_MGR")
    catalog_staff = token(options.jwt_secret, "usr-bulk-staff", "PRODUCT_STAFF")
    customer = token(options.jwt_secret, "usr-bulk-heavy", "CUSTOMER")
    endpoints = {
        "storefrontList": ("/products?limit=10", None),
        "storefrontSearch": ("/products?q=backpack&limit=10", None),
        "storefrontDeepPage": ("/products?limit=10&page=200", None),
        "myOrders": ("/orders?limit=20", customer),
        "staffOrders": ("/admin/orders?limit=20", staff),
        "staffProductSearch": ("/admin/products?q=Bulk%20Backpack%2099&limit=20", catalog_staff),
    }
    timings, checks = {}, []
    for name, (path, bearer) in endpoints.items():
        headers = {"Authorization": f"Bearer {bearer}"} if bearer else {}
        results = [http_call("GET", f"{options.url}/api/v1{path}", headers=headers) for _ in range(20)]
        ordered = sorted(elapsed for _, _, elapsed in results)
        statuses = sorted({status for status, _, _ in results})
        timings[name] = round(ordered[18], 1)
        checks.append(check(name, f"200, p95 <= {P95_LIMIT_MS:.0f} ms", f"{statuses}, {ordered[18]:.0f} ms", statuses == [200] and ordered[18] <= P95_LIMIT_MS))
    checks.append(check("dataSize", f"{ORDERS} orders", orders, orders >= ORDERS))
    passed = all(item["passed"] for item in checks)
    print(json.dumps({"scenario": "large-data", "status": "PASSED" if passed else "FAILED", "metrics": {"orders": orders, "skus": skus, "p95Ms": timings}, "checks": checks}))
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())
