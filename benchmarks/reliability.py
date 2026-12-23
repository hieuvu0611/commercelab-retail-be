"""Runs reliability scenarios against a running stack and reports the measured results to the backoffice."""

from __future__ import annotations

import argparse
import concurrent.futures
import hashlib
import hmac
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


def http_call(method: str, url: str, body: Any = None, headers: dict[str, str] | None = None) -> tuple[int, dict[str, Any], float]:
    data = body if isinstance(body, bytes) else None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(url, data=data, method=method, headers={"Content-Type": "application/json", **(headers or {})})
    started = time.perf_counter()
    try:
        with urllib.request.urlopen(request, timeout=10) as response:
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

    def metrics(self) -> dict[str, float]:
        ordered = sorted(self.latencies)
        return {
            "requests": self.total,
            "failures": self.failures,
            "errorRatePct": round(100.0 * self.failures / self.total, 3) if self.total else 0.0,
            "rps": round(self.total / self.seconds, 1) if self.seconds else 0.0,
            "p95Ms": round(percentile(ordered, 95), 1) if ordered else 0.0,
            "p99Ms": round(percentile(ordered, 99), 1) if ordered else 0.0,
        }


def drive(url: str, rps: int, seconds: float, workers: int = 64, until: Callable[[], bool] | None = None) -> Traffic:
    traffic, lock = Traffic(), threading.Lock()

    def one() -> None:
        status, _, latency = http_call("GET", url)
        with lock:
            traffic.total += 1
            if status == 200:
                traffic.latencies.append(latency)
            else:
                traffic.failures += 1

    started = time.perf_counter()
    with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as pool:
        sent = 0
        while time.perf_counter() - started < seconds or (until is not None and not until()):
            pool.submit(one)
            sent += 1
            time.sleep(max(0.0, started + sent / rps - time.perf_counter()))
    traffic.seconds = time.perf_counter() - started
    return traffic


class Run:
    def __init__(self, options: argparse.Namespace, scenario_id: str, run_id: str | None = None) -> None:
        self.options = options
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
        code, body, _ = http_call(
            "PUT", f"{self.options.report_url}/backoffice/reliability/runs/{self.run_id}", payload,
            {"X-Internal-Token": os.environ["INTERNAL_SERVICE_TOKEN"]},
        )
        if code != 200:
            print(f"report rejected: {code} {body.get('message')}", file=sys.stderr)


def traffic_checks(traffic: Traffic) -> list[dict[str, Any]]:
    m = traffic.metrics()
    return [
        check("errorRate", f"<= {ERROR_RATE_LIMIT_PCT}%", f"{m['errorRatePct']}%", traffic.total > 0 and m["errorRatePct"] <= ERROR_RATE_LIMIT_PCT),
        check("p95Latency", f"<= {P95_LIMIT_MS:.0f} ms", f"{m['p95Ms']} ms", bool(traffic.latencies) and m["p95Ms"] <= P95_LIMIT_MS),
    ]


def load_profile(run: Run, stages: list[tuple[int, float]]) -> tuple[dict[str, float], list[dict[str, Any]]]:
    combined = Traffic()
    for index, (rps, seconds) in enumerate(stages):
        stage = drive(run.options.url + READ_PATH, rps, seconds)
        combined.latencies += stage.latencies
        combined.failures += stage.failures
        combined.total += stage.total
        combined.seconds += stage.seconds
        run.report("RUNNING", int(100 * (index + 1) / (len(stages) + 1)), combined.metrics())
    return combined.metrics(), traffic_checks(combined)


def step_load(run: Run):
    rps = run.options.rps
    return load_profile(run, [(rps, 20), (rps * 2, 20), (rps * 4, 20)])


def spike(run: Run):
    rps = run.options.rps
    return load_profile(run, [(rps, 15), (rps * 10, 15), (rps, 15)])


def soak(run: Run):
    slices = max(1, run.options.soak_minutes)
    return load_profile(run, [(run.options.rps, 60)] * slices)


def breakpoint_search(run: Run):
    highest, metrics, rps = 0, {}, run.options.rps
    for level in range(6):
        traffic = drive(run.options.url + READ_PATH, rps, 15)
        if not all(item["passed"] for item in traffic_checks(traffic)):
            break
        highest, metrics, rps = rps, traffic.metrics(), rps * 2
        run.report("RUNNING", int(100 * (level + 1) / 7), metrics)
    return {**metrics, "highestPassingRps": highest}, [
        check("sustainedRps", f">= {run.options.rps} rps", f"{highest} rps", highest >= run.options.rps)
    ]


def new_buyer(run: Run, sku: str) -> tuple[dict[str, str], str]:
    base = run.options.url + "/api/v1"
    email = f"reliability.{uuid.uuid4().hex}@example.com"
    code, body, _ = http_call("POST", f"{base}/auth/register", {"email": email, "password": f"Rel-{uuid.uuid4().hex}", "fullName": "Reliability Buyer"})
    if code != 201:
        raise RuntimeError(f"register failed: {code} {body.get('code')}")
    auth = {"Authorization": f"Bearer {body['data']['accessToken']}"}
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


def contention_target(options: argparse.Namespace) -> tuple[str | None, int | None]:
    if not options.contention_query:
        return options.contention_sku, options.contention_stock
    output = subprocess.run(shlex.split(options.contention_query), check=True, capture_output=True, text=True).stdout.split()
    if len(output) != 2:
        raise RuntimeError("no SKU with available stock was found")
    return output[0], int(output[1])


def last_item_contention(run: Run):
    sku, stock = contention_target(run.options)
    if not sku or stock is None:
        raise RuntimeError("needs --contention-sku and --contention-stock (the units available right now)")
    buyers = [new_buyer(run, sku) for _ in range(stock + 10)]
    results = in_parallel(len(buyers), lambda i: place_order(run, buyers[i], f"contention-{run.run_id}-{i}"))
    sold = sum(1 for code, _ in results if code in (200, 201))
    errors = server_errors(results)
    return {"buyers": len(buyers), "sold": sold, "stock": stock}, [
        check("noOversell", f"exactly {stock} orders", sold, sold == stock),
        check("noServerErrors", "0", errors, errors == 0),
    ]


def duplicate_checkout(run: Run):
    buyer = new_buyer(run, run.options.sku)
    results = in_parallel(10, lambda _: place_order(run, buyer, f"dup-{run.run_id}"))
    orders = {body["data"]["orderId"] for code, body in results if code in (200, 201)}
    errors = server_errors(results)
    return {"attempts": len(results), "distinctOrders": len(orders)}, [
        check("oneOrder", "1 order", len(orders), len(orders) == 1),
        check("noServerErrors", "0", errors, errors == 0),
    ]


def duplicate_webhook(run: Run):
    secret = os.environ.get("PAYMENT_WEBHOOK_SECRET")
    if not secret:
        raise RuntimeError("needs PAYMENT_WEBHOOK_SECRET")
    buyer = new_buyer(run, run.options.sku)
    code, body = place_order(run, buyer, f"hook-{run.run_id}")
    if code not in (200, 201):
        raise RuntimeError(f"order failed: {code} {body.get('code')}")
    order = body["data"]
    total = order["totalPayableVnd"]
    raw = json.dumps({"eventId": f"evt-{run.run_id}", "attemptId": f"PAY-{order['orderId']}", "outcome": "CAPTURED", "amountVnd": total}).encode()
    signature = hmac.new(secret.encode(), raw, hashlib.sha256).hexdigest()
    url = f"{run.options.url}/api/v1/payments/webhooks/simulator"
    results = in_parallel(10, lambda _: http_call("POST", url, raw, {"X-Signature": signature})[:2])
    captured = {reply["data"]["capturedAmountVnd"] for status, reply in results if status == 200}
    rejected = sum(1 for status, _ in results if status != 200)
    return {"deliveries": len(results), "rejected": rejected}, [
        check("capturedOnce", f"{total} VND", sorted(captured), captured == {total}),
        check("allAcknowledged", "0 rejected", rejected, rejected == 0),
    ]


def shell(command: str) -> None:
    subprocess.run(shlex.split(command), check=True)


def zero_downtime_deploy(run: Run):
    command = run.options.deploy_command
    if not command:
        raise RuntimeError("needs --deploy-command (for example a rolling restart)")
    done, failure = threading.Event(), []

    def deploy() -> None:
        try:
            time.sleep(5)
            shell(command)
            time.sleep(5)
        except (OSError, subprocess.CalledProcessError) as error:
            failure.append(str(error))
        finally:
            done.set()

    worker = threading.Thread(target=deploy)
    worker.start()
    traffic = drive(run.options.url + READ_PATH, run.options.rps, 10, until=done.is_set)
    worker.join()
    if failure:
        raise RuntimeError(f"deploy command failed: {failure[0]}")
    return traffic.metrics(), [check("zeroFailedRequests", "0 failed", traffic.failures, traffic.total > 0 and traffic.failures == 0)]


def outage(inject: str, restore: str):
    def scenario(run: Run):
        stop = getattr(run.options, inject)
        start = getattr(run.options, restore) if restore else None
        if not stop or (restore and not start):
            raise RuntimeError(f"needs --{inject.replace('_', '-')}" + (f" and --{restore.replace('_', '-')}" if restore else ""))
        url = run.options.url + READ_PATH
        shell(stop)
        try:
            during = drive(url, run.options.rps, 15)
        finally:
            if start:
                shell(start)
        run.report("RUNNING", 60, during.metrics())
        restored = time.perf_counter()
        recovery = None
        while time.perf_counter() - restored < RECOVERY_LIMIT_SECONDS:
            if all(http_call("GET", url)[0] == 200 for _ in range(5)):
                recovery = round(time.perf_counter() - restored, 1)
                break
            time.sleep(1)
        after = drive(url, run.options.rps, 10)
        metrics = {**after.metrics(), "failuresDuringOutage": during.failures, "recoverySeconds": recovery if recovery is not None else -1}
        return metrics, [
            check("recovers", f"<= {RECOVERY_LIMIT_SECONDS:.0f} s", "never" if recovery is None else f"{recovery} s", recovery is not None),
            check("healthyAfterwards", "0 failed", after.failures, after.total > 0 and after.failures == 0),
        ]

    return scenario


SCENARIOS: dict[str, Callable[[Run], tuple[dict[str, float], list[dict[str, Any]]]]] = {
    "step-load": step_load,
    "spike": spike,
    "soak": soak,
    "breakpoint": breakpoint_search,
    "last-item-contention": last_item_contention,
    "duplicate-checkout": duplicate_checkout,
    "duplicate-webhook": duplicate_webhook,
    "zero-downtime-deploy": zero_downtime_deploy,
    "service-kill": outage("kill_command", ""),
    "database-outage": outage("database_stop", "database_start"),
    "redis-outage": outage("redis_stop", "redis_start"),
    "broker-outage": outage("broker_stop", "broker_start"),
}


def capabilities(options: argparse.Namespace) -> list[str]:
    requirements = {
        "last-item-contention": bool(options.contention_query or (options.contention_sku and options.contention_stock is not None)),
        "duplicate-webhook": bool(os.environ.get("PAYMENT_WEBHOOK_SECRET")),
        "zero-downtime-deploy": bool(options.deploy_command),
        "service-kill": bool(options.kill_command),
        "database-outage": bool(options.database_stop and options.database_start),
        "redis-outage": bool(options.redis_stop and options.redis_start),
        "broker-outage": bool(options.broker_stop and options.broker_start),
    }
    return [scenario_id for scenario_id in SCENARIOS if requirements.get(scenario_id, True)]


def claim(options: argparse.Namespace, busy: bool = False) -> dict[str, str] | None:
    code, body, _ = http_call(
        "POST", f"{options.report_url}/backoffice/reliability/claim",
        {"target": options.url, "commitSha": options.commit, "capabilities": capabilities(options), "busy": busy},
        {"X-Internal-Token": os.environ["INTERNAL_SERVICE_TOKEN"]},
    )
    if code not in (200, 201):
        print(f"claim failed: {code} {body.get('message')}", file=sys.stderr)
        return None
    return body["data"]["run"]


def watch(options: argparse.Namespace, heartbeat_seconds: float = 3.0) -> None:
    busy = threading.Event()

    def keep_alive() -> None:
        while True:
            time.sleep(heartbeat_seconds)
            if busy.is_set():
                claim(options, busy=True)

    threading.Thread(target=keep_alive, daemon=True).start()
    while True:
        claimed = claim(options)
        if claimed:
            busy.set()
            try:
                execute(options, claimed["scenarioId"], claimed["runId"])
            finally:
                busy.clear()
        time.sleep(heartbeat_seconds)


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scenarios", nargs="*", metavar="scenario", help=f"all, or any of: {', '.join(SCENARIOS)}")
    parser.add_argument("--watch", action="store_true", help="Wait for runs started from the admin page")
    parser.add_argument("--url", default="http://127.0.0.1:8080", help="API gateway of the stack under test")
    parser.add_argument("--report-url", help="Backoffice API base ending in /api/v1; needs INTERNAL_SERVICE_TOKEN")
    parser.add_argument("--commit", default=None)
    parser.add_argument("--rps", type=int, default=20)
    parser.add_argument("--soak-minutes", type=int, default=10)
    parser.add_argument("--sku", default="SKU-BOTTLE-BLUE-500ML")
    parser.add_argument("--contention-sku")
    parser.add_argument("--contention-stock", type=int)
    parser.add_argument("--contention-query", help="Command printing '<sku> <available>' for a fresh contention target")
    for name in ("deploy-command", "kill-command", "database-stop", "database-start", "redis-stop", "redis-start", "broker-stop", "broker-start"):
        parser.add_argument(f"--{name}")
    options = parser.parse_args(argv)
    unknown = [name for name in options.scenarios if name not in (*SCENARIOS, "all")]
    if unknown:
        parser.error(f"unknown scenario: {', '.join(unknown)}")
    return options


def execute(options: argparse.Namespace, scenario_id: str, run_id: str | None = None) -> bool:
    run = Run(options, scenario_id, run_id)
    run.report("RUNNING", 0)
    try:
        metrics, checks = SCENARIOS[scenario_id](run)
    except (RuntimeError, OSError, KeyError, subprocess.CalledProcessError) as error:
        run.report("ERROR", 100, note=str(error))
        return False
    passed = all(item["passed"] for item in checks)
    run.report("PASSED" if passed else "FAILED", 100, metrics, checks)
    return passed


def main() -> int:
    options = parse_args()
    if options.report_url and not os.environ.get("INTERNAL_SERVICE_TOKEN"):
        print("--report-url needs INTERNAL_SERVICE_TOKEN", file=sys.stderr)
        return 2
    if options.watch:
        if not options.report_url:
            print("--watch needs --report-url", file=sys.stderr)
            return 2
        watch(options)
    if not options.scenarios:
        print("name at least one scenario or use --watch", file=sys.stderr)
        return 2
    chosen = list(SCENARIOS) if "all" in options.scenarios else options.scenarios
    results = [execute(options, scenario_id) for scenario_id in chosen]
    return 0 if all(results) else 1


if __name__ == "__main__":
    sys.exit(main())
