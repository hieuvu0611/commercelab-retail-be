"""Shared traffic, reporting and checkout helpers for the reliability scenarios."""

from __future__ import annotations

import argparse
import concurrent.futures
import json
import os
import shlex
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
import uuid
from dataclasses import dataclass, field
from typing import Any, Callable

from bench_common import percentile

P95_LIMIT_MS = 500.0
ERROR_RATE_LIMIT_PCT = 1.0
RECOVERY_LIMIT_SECONDS = 60.0
READ_PATH = "/api/v1/products?limit=10"
# Cloudflare rejects Python-urllib's default User-Agent with HTTP 403 (error code 1010).
USER_AGENT = "CommerceLab-ReliabilityRunner/1.0"


class FaultNotProven(RuntimeError):
    pass


class Unsupported(FaultNotProven):
    pass


def http_call(method: str, url: str, body: Any = None, headers: dict[str, str] | None = None,
              timeout: float = 10) -> tuple[int, dict[str, Any], float]:
    data = body if isinstance(body, bytes) else None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(
        url, data=data, method=method,
        headers={"Content-Type": "application/json", "User-Agent": USER_AGENT, **(headers or {})},
    )
    started = time.perf_counter()
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            status, raw = response.status, response.read()
    except urllib.error.HTTPError as error:
        status, raw = error.code, error.read()
    except (urllib.error.URLError, OSError):
        status, raw = 0, b""
    elapsed = (time.perf_counter() - started) * 1000.0
    try:
        parsed = json.loads(raw) if raw else {}
    except json.JSONDecodeError:
        parsed = {}
    return status, parsed if isinstance(parsed, dict) else {}, elapsed


def check(name: str, expected: str, actual: Any, passed: bool) -> dict[str, Any]:
    return {"name": name, "expected": expected, "actual": str(actual), "passed": bool(passed)}


@dataclass
class Traffic:
    latencies: list[float] = field(default_factory=list)
    failures: int = 0
    total: int = 0
    seconds: float = 0.0
    rate_limited: int = 0

    def metrics(self) -> dict[str, float]:
        ordered = sorted(self.latencies)
        return {
            "requests": self.total,
            "failures": self.failures,
            "rateLimited": self.rate_limited,
            "errorRatePct": round(100.0 * self.failures / self.total, 3) if self.total else 0.0,
            "rps": round(self.total / self.seconds, 1) if self.seconds else 0.0,
            "p95Ms": round(percentile(ordered, 95), 1) if ordered else 0.0,
            "p99Ms": round(percentile(ordered, 99), 1) if ordered else 0.0,
        }


def drive(url: str, rps: int, seconds: float, workers: int = 64, until: Callable[[], bool] | None = None,
          headers: dict[str, str] | None = None) -> Traffic:
    traffic, lock = Traffic(), threading.Lock()

    def one(submitted: float) -> None:
        status, _, _ = http_call("GET", url, headers=headers)
        latency = (time.perf_counter() - submitted) * 1000.0
        with lock:
            traffic.total += 1
            if status == 200:
                traffic.latencies.append(latency)
            else:
                traffic.failures += 1
                traffic.rate_limited += status == 429

    started = time.perf_counter()
    with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as pool:
        sent = 0
        while time.perf_counter() - started < seconds or (until is not None and not until()):
            pool.submit(one, time.perf_counter())
            sent += 1
            time.sleep(max(0.0, started + sent / rps - time.perf_counter()))
    traffic.seconds = time.perf_counter() - started
    return traffic


def wait_until(condition: Callable[[], bool], seconds: float = RECOVERY_LIMIT_SECONDS) -> float | None:
    started = time.perf_counter()
    while time.perf_counter() - started < seconds:
        if condition():
            return round(time.perf_counter() - started, 1)
        time.sleep(1)
    return None


class Run:
    def __init__(self, options: argparse.Namespace, scenario_id: str, run_id: str | None = None,
                 params: dict[str, Any] | None = None) -> None:
        self.options = options
        self.params = params or {}
        self.scenario_id = scenario_id
        self.run_id = run_id or f"{scenario_id}-{uuid.uuid4().hex[:12]}"[:64]

    def report(self, status: str, progress: int, metrics: dict[str, float] | None = None,
               checks: list[dict[str, Any]] | None = None, note: str | None = None) -> None:
        payload = {
            "scenarioId": self.scenario_id, "status": status, "progress": progress, "target": self.options.url,
            "commitSha": self.options.commit, "metrics": metrics or {}, "checks": checks or [], "note": note,
        }
        print(json.dumps({"runId": self.run_id, **payload}))
        if not self.options.report_url:
            return
        if status == "SKIPPED":
            payload = {**payload, "status": "ERROR", "note": f"SKIPPED: {note}"}
        code, body, _ = http_call(
            "PUT", f"{self.options.report_url}/backoffice/reliability/runs/{self.run_id}", payload,
            {"X-Internal-Token": os.environ["INTERNAL_SERVICE_TOKEN"]},
        )
        if code != 200:
            print(f"report rejected: {code} {body.get('message')}", file=sys.stderr)


def base_rate(run: Run) -> int:
    return run.params.get("rps") or run.options.rps


def traffic_checks(traffic: Traffic) -> list[dict[str, Any]]:
    m = traffic.metrics()
    return [
        check("errorRate", f"<= {ERROR_RATE_LIMIT_PCT}%", f"{m['errorRatePct']}%", traffic.total > 0 and m["errorRatePct"] <= ERROR_RATE_LIMIT_PCT),
        check("p95Latency", f"<= {P95_LIMIT_MS:.0f} ms", f"{m['p95Ms']} ms", bool(traffic.latencies) and m["p95Ms"] <= P95_LIMIT_MS),
    ]


def sign_up(run: Run) -> dict[str, str]:
    email = f"reliability.{uuid.uuid4().hex}@example.com"
    code, body, _ = http_call("POST", f"{run.options.url}/api/v1/auth/register",
                              {"email": email, "password": f"Rel-{uuid.uuid4().hex}", "fullName": "Reliability Buyer"})
    if code != 201:
        raise RuntimeError(f"register failed: {code} {body.get('code')}")
    return {"Authorization": f"Bearer {body['data']['accessToken']}"}


def target_sku(run: Run) -> str:
    if run.options.sku:
        return run.options.sku
    products = http_call("GET", run.options.url + READ_PATH)[1].get("data") or []
    low_stock = None
    for product in products:
        detail = http_call("GET", f"{run.options.url}/api/v1/products/{product['slug']}")[1].get("data") or {}
        for sku in detail.get("skus") or []:
            if sku.get("unitPriceVnd") is None:
                continue
            if sku.get("availability") == "IN_STOCK":
                return sku["skuId"]
            if sku.get("availability") == "LOW":
                low_stock = low_stock or sku["skuId"]
    if low_stock:
        return low_stock
    raise RuntimeError("the catalogue offers no priced SKU in stock; set RELIABILITY_SKU")


def new_buyer(run: Run, sku: str) -> tuple[dict[str, str], str]:
    base = run.options.url + "/api/v1"
    auth = sign_up(run)
    address = {"recipient": "Reliability Buyer", "phone": "0901234567", "line1": "12 Nguyen Hue", "ward": "Ben Nghe",
               "district": "District 1", "province": "Ho Chi Minh City", "isDefault": True}
    code, body, _ = http_call("POST", f"{base}/users/me/addresses", address, auth)
    if code not in (200, 201):
        raise RuntimeError(f"address failed: {code} {body.get('code')}")
    address_id = body["data"]["id"]
    code, body, _ = http_call("PUT", f"{base}/carts/me/items/{sku}", {"quantity": 1}, auth)
    if code != 200:
        raise RuntimeError(f"cart failed: {code} {body.get('code')}")
    code, body, _ = http_call("POST", f"{base}/quotes", {"addressId": address_id}, auth)
    if code not in (200, 201):
        raise RuntimeError(f"quote failed: {code} {body.get('code')}")
    return auth, body["data"]["quoteId"]


def place_order(run: Run, buyer: tuple[dict[str, str], str], key: str) -> tuple[int, dict[str, Any]]:
    auth, quote_id = buyer
    code, body, _ = http_call("POST", f"{run.options.url}/api/v1/orders", {"quoteId": quote_id, "paymentMethod": "PREPAID"},
                              {**auth, "Idempotency-Key": key})
    return code, body


def in_parallel(count: int, job: Callable[[int], tuple[int, dict[str, Any]]]) -> list[tuple[int, dict[str, Any]]]:
    with concurrent.futures.ThreadPoolExecutor(max_workers=count) as pool:
        return list(pool.map(job, range(count)))


def server_errors(results: list[tuple[int, dict[str, Any]]]) -> int:
    return sum(1 for code, _ in results if code == 0 or code >= 500)


def shell(command: str) -> None:
    subprocess.run(shlex.split(command), check=True)
