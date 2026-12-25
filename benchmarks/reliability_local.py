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
import uuid
from typing import Any, Callable

from reliability_core import Run, Traffic, check, drive, http_call, in_parallel, place_order, server_errors, wait_until
from reliability_profile import ENVIRONMENTS, port, refusal, service, setting
from reliability_resilience import ORDER_DATABASE_ROLE, POISON_GROUP, rpk, sql

SKU = os.environ.get("RELIABILITY_SKU") or "SKU-BOTTLE-BLUE-500ML"
CONSUMED_STATES = ("RESERVED", "CONSUMED")
Buyer = dict[str, Any]


def compose(run: Run, *arguments: str, env: dict[str, str] | None = None) -> str:
    command = [*shlex.split(run.options.compose), *arguments]
    return subprocess.run(command, check=True, capture_output=True, text=True, env={**os.environ, **(env or {})}).stdout


def redis(run: Run, *arguments: str) -> str:
    return compose(run, "exec", "-T", service("redis"), "redis-cli", *arguments).strip()


def api(run: Run, path: str) -> str:
    return f"{run.options.url}/api/v1{path}"


def call(run: Run, method: str, path: str, buyer: Buyer | None = None, body: Any = None, headers: dict[str, str] | None = None) -> tuple[int, dict[str, Any], float]:
    auth = {"Authorization": f"Bearer {buyer['access']}"} if buyer else {}
    return http_call(method, api(run, path), body, {**auth, **(headers or {})})


def expect(result: tuple[int, dict[str, Any], float], *codes: int) -> dict[str, Any]:
    status, body, _ = result
    if status not in codes:
        raise RuntimeError(f"unexpected {status} {body.get('code')} {body.get('message')}")
    return body.get("data") or {}


def register(run: Run) -> Buyer:
    email, password = f"p28.{uuid.uuid4().hex}@example.com", f"Rel-{uuid.uuid4().hex}"
    data = expect(call(run, "POST", "/auth/register", body={"email": email, "password": password, "fullName": "Reliability Buyer"}), 201)
    buyer = {"email": email, "password": password, "access": data["accessToken"], "refresh": data.get("refreshToken")}
    address = {"recipient": "Reliability Buyer", "phone": "0901234567", "line1": "12 Nguyen Hue", "ward": "Ben Nghe",
               "district": "District 1", "province": "Ho Chi Minh City", "isDefault": True}
    buyer["address"] = expect(call(run, "POST", "/users/me/addresses", buyer, address), 200, 201)["id"]
    return buyer


def quoted(run: Run, buyer: Buyer, voucher: str = "") -> Buyer:
    expect(call(run, "PUT", f"/carts/me/items/{SKU}", buyer, {"quantity": 1}), 200)
    body = {"addressId": buyer["address"], **({"voucherCode": voucher} if voucher else {})}
    return {**buyer, "quote": expect(call(run, "POST", "/quotes", buyer, body), 200, 201)["quoteId"]}


def order(run: Run, buyer: Buyer, key: str) -> tuple[int, dict[str, Any]]:
    return place_order(run, ({"Authorization": f"Bearer {buyer['access']}"}, buyer["quote"]), key)


def stock_up(run: Run, units: int = 100000) -> None:
    sql(run, f"UPDATE inventory.stock_items SET on_hand = on_hand + {units} WHERE sku_id = '{SKU}'")


def p95(values: list[float]) -> float:
    ordered = sorted(values)
    return round(ordered[max(0, int(len(ordered) * 0.95) - 1)], 1) if ordered else 0.0


def write_path(run: Run):
    stock_up(run)
    buyers = [register(run) for _ in range(90)]
    latencies, failures, lock = [], [], threading.Lock()

    def step(method: str, path: str, buyer: Buyer, body: Any, headers: dict[str, str] | None = None) -> dict[str, Any]:
        status, reply, elapsed = call(run, method, path, buyer, body, headers)
        with lock:
            latencies.append(elapsed)
            if status not in (200, 201):
                failures.append(f"{method} {path.split('/')[1]} {status} {reply.get('code')}")
        return reply.get("data") or {}

    def flow(buyer: Buyer) -> None:
        step("PUT", f"/carts/me/items/{SKU}", buyer, {"quantity": 1})
        quote = step("POST", "/quotes", buyer, {"addressId": buyer["address"]})
        if quote:
            step("POST", "/orders", buyer, {"quoteId": quote["quoteId"], "paymentMethod": "PREPAID"}, {"Idempotency-Key": uuid.uuid4().hex})

    started = time.perf_counter()
    with concurrent.futures.ThreadPoolExecutor(max_workers=64) as pool:
        for index, buyer in enumerate(buyers):
            pool.submit(flow, buyer)
            time.sleep(max(0.0, started + (index + 1) / run.options.flows - time.perf_counter()))
    seconds = time.perf_counter() - started
    rate = round(100 * len(failures) / len(latencies), 2)
    return {"requests": len(latencies), "rps": round(len(latencies) / seconds, 1), "failures": sorted(set(failures))}, [
        check("errorRate", "<= 1%", f"{rate}%", rate <= 1),
        check("p95Latency", "<= 800 ms", f"{p95(latencies)} ms", p95(latencies) <= 800),
    ]


MONGO_SHELL = ('mongosh --quiet -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" '
               '--authenticationDatabase admin "$1" --eval "$2"')


def mongo_database() -> str:
    return setting("MONGO_DATABASE", "commerce_lab_doc")


def mongo(run: Run, script: str) -> str:
    return compose(run, "exec", "-T", service("mongodb"), "sh", "-c", MONGO_SHELL, "sh", mongo_database(), script).strip()


def cache_stampede(run: Run):
    url, rounds, concurrent_reads = api(run, "/categories"), 5, 50
    http_call("GET", url)
    cached = redis(run, "--scan", "--pattern", "catalog:categories:*").split()
    mongo(run, "db.setProfilingLevel(0); db.system.profile.drop(); db.setProfilingLevel(2)")
    results = []
    try:
        for _ in range(rounds):
            redis(run, "DEL", *cached)
            with concurrent.futures.ThreadPoolExecutor(max_workers=concurrent_reads) as pool:
                results += list(pool.map(lambda _: http_call("GET", url), range(concurrent_reads)))
        queries = int(mongo(run, f"db.system.profile.countDocuments({{ns: '{mongo_database()}.catalog_categories', op: 'query'}})"))
    finally:
        mongo(run, "db.setProfilingLevel(0)")
    failures = sum(1 for status, _, _ in results if status != 200)
    slow = p95([elapsed for _, _, elapsed in results])
    return {"requests": len(results), "databaseQueries": queries, "queriesPerColdCache": queries / rounds, "p95Ms": slow}, [
        check("faultReached", f"more than one database read per cold cache", queries, queries > rounds),
        check("errorRate", "0 failed", failures, failures == 0),
        check("p95Latency", "<= 500 ms", f"{slow} ms", slow <= 500),
    ]


def resources(run: Run) -> dict[str, int]:
    measured = {
        "postgresConnections": int(sql(run, f"SELECT count(*) FROM pg_stat_activity WHERE datname = '{setting('DATABASE', 'commerce_lab')}'")),
        "redisClients": int(redis(run, "INFO", "clients").split("connected_clients:")[1].split()[0]),
    }
    for name in map(service, ("gateway", "catalog", "order", "inventory", "payment", "iam")):
        measured[f"{name}.fds"] = int(compose(run, "exec", "-T", name, "sh", "-c", "ls /proc/1/fd | wc -l"))
    for role in ("payment", "iam", "fulfillment", "ledger"):
        text = compose(run, "exec", "-T", service(role), "wget", "-qO-", f"http://localhost:{port(role)}/metrics")
        measured[f"{service(role)}.goroutines"] = int(next(line for line in text.splitlines() if line.startswith("commercelab_goroutines{")).split()[-1])
    return measured


def leaks(run: Run):
    stock_up(run)
    buyers = [register(run) for _ in range(30)]

    def load() -> Traffic:
        with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
            reads = pool.submit(drive, api(run, "/products?limit=10"), run.options.rps * 2, 40)
            for index, buyer in enumerate(buyers):
                order(run, quoted(run, buyer), f"leak-{run.run_id}-{index}")
            return reads.result()

    load()
    time.sleep(60)
    before = resources(run)
    traffic = load()
    time.sleep(60)
    after = resources(run)
    grown = {name: f"{before[name]}->{after[name]}" for name in before if after[name] > before[name] * 1.1 + 2}
    return {"before": before, "after": after, "requests": traffic.total}, [
        check("backToBaseline", "within 10% + 2 after 60 s", grown or "all within", not grown),
    ]


def redis_full(run: Run):
    buyers = [register(run) for _ in range(20)]
    for buyer in buyers:
        expect(call(run, "PUT", f"/carts/me/items/{SKU}", buyer, {"quantity": 1}), 200)
    time.sleep(2)
    container = compose(run, "ps", "-q", service("redis")).strip()

    def restarts() -> int:
        return int(subprocess.run(["docker", "inspect", "-f", "{{.RestartCount}}", container], check=True, capture_output=True, text=True).stdout)

    before = restarts()
    fill = subprocess.run([*shlex.split(run.options.compose), "exec", "-T", service("redis"), "redis-benchmark", "-q", "-t", "set", "-d", "100000", "-n", "4000", "-r", "1000000"], capture_output=True, text=True)
    refused = "OOM command not allowed" in fill.stdout + fill.stderr
    time.sleep(10)
    wait_until(lambda: subprocess.run([*shlex.split(run.options.compose), "exec", "-T", service("redis"), "redis-cli", "ping"], capture_output=True).returncode == 0)
    crashed = restarts() - before
    info = dict(line.split(":", 1) for line in (redis(run, "INFO", "stats") + "\n" + redis(run, "INFO", "memory")).splitlines() if ":" in line)
    evicted, used, limit = int(info["evicted_keys"]), int(info["used_memory"]), int(info["maxmemory"])
    kept = sum(1 for buyer in buyers if expect(call(run, "GET", "/carts/me", buyer), 200).get("items"))
    signed_in = sum(1 for buyer in buyers if call(run, "GET", "/carts/me", buyer)[0] == 200)
    add_status = call(run, "PUT", f"/carts/me/items/{SKU}", buyers[0], {"quantity": 2})[0]
    sign_in = call(run, "POST", "/auth/login", body={"email": buyers[0]["email"], "password": buyers[0]["password"]})[0]
    redis(run, "FLUSHALL")
    return {"signInWhileFull": sign_in, "evictedKeys": evicted, "usedMemory": used, "writeWhileFull": add_status, "fillExit": fill.returncode}, [
        check("redisStaysUp", "0 restarts", f"{crashed} restarts", crashed == 0),
        check("faultReached", "writes refused, evictions or a crash", f"refused={refused}, {evicted} evicted, {used} of {limit} bytes", refused or crashed > 0 or evicted > 0),
        check("cartsKept", "20 of 20", f"{kept} of 20", kept == 20),
        check("sessionsKept", "20 of 20", f"{signed_in} of 20", signed_in == 20),
        check("writeRefusedClearly", "200 or 503", add_status, add_status in (200, 503)),
    ]


def pool_exhaustion(run: Run):
    buyer = register(run)
    holder = subprocess.Popen([*shlex.split(run.options.compose), "exec", "-T", service("postgres"), "psql",
                               "-U", setting("DATABASE_SUPERUSER", "postgres"), "-d", setting("DATABASE", "commerce_lab"), "-c",
                               "BEGIN; LOCK TABLE orders.orders IN ACCESS EXCLUSIVE MODE; SELECT pg_sleep(30); COMMIT;"],
                              stdout=subprocess.DEVNULL)
    try:
        time.sleep(3)
        with concurrent.futures.ThreadPoolExecutor(max_workers=20) as pool:
            pending = [pool.submit(call, run, "GET", "/orders", buyer) for _ in range(20)]
            time.sleep(2)
            waiting = int(sql(run, "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' "
                          f"AND usename = '{setting('ORDER_DATABASE_ROLE', ORDER_DATABASE_ROLE)}'"))
            results = [future.result() for future in pending]
    finally:
        holder.wait()
    statuses = sorted({status for status, _, _ in results})
    slowest = round(max(elapsed for _, _, elapsed in results))
    recovered = wait_until(lambda: call(run, "GET", "/orders", buyer)[0] == 200)
    return {"waitingConnections": waiting, "statuses": statuses, "slowestMs": slowest}, [
        check("faultReached", "6 pool connections blocked", waiting, waiting >= 6),
        check("fast503", "only 503, <= 5000 ms", f"{statuses} in {slowest} ms (0 = client gave up at 10 s)", statuses == [503] and slowest <= 5000),
        check("recovers", "200 after release", recovered, recovered is not None),
    ]


def consumer_lag(run: Run):
    stock_up(run)
    ledger, group = service("ledger"), setting("POISON_GROUP", POISON_GROUP)
    buyers = [quoted(run, register(run)) for _ in range(60)]

    def lag() -> dict[str, int]:
        found = {}
        for line in rpk(run, "group", "list").splitlines()[1:]:
            name = line.split()[-1] if line.split() else ""
            if name.startswith(setting("LEDGER_GROUP_PREFIX", "ledger")):
                rows = rpk(run, "group", "describe", name).splitlines()
                found[name] = next((int(row.split()[1]) for row in rows if row.startswith("TOTAL-LAG")), 0)
        return found

    compose(run, "stop", ledger)
    try:
        results = in_parallel(8, lambda i: order(run, buyers[i], f"lag-{run.run_id}-{i}"))
        results += [order(run, buyers[i], f"lag-{run.run_id}-{i}") for i in range(8, len(buyers))]
        time.sleep(5)
        peak = lag()
    finally:
        compose(run, "start", ledger)
    started = time.perf_counter()
    drained = wait_until(lambda: sum(lag().values()) == 0, 300)
    return {"ordersPlaced": sum(1 for code, _ in results if code == 201), "peakLag": peak, "drainGroup": group}, [
        check("faultReached", "lag > 0", sum(peak.values()), sum(peak.values()) > 0),
        check("drained", "<= 300 s", "never" if drained is None else f"{round(time.perf_counter() - started, 1)} s", drained is not None),
    ]


def reconcile(run: Run, buyers: list[Buyer], keys: list[str]) -> list[dict[str, Any]]:
    def settle(index: int) -> tuple[int, dict[str, Any]]:
        reply: tuple[int, dict[str, Any]] = (0, {})
        for _ in range(5):
            reply = order(run, buyers[index], keys[index])
            if reply[0] in (200, 201):
                break
            time.sleep(3)
        return reply

    replies = [settle(index) for index in range(len(buyers))]
    emails = ",".join(f"'{buyer['email']}'" for buyer in buyers)
    mine = f"SELECT order_id, status FROM orders.orders WHERE user_id IN (SELECT id::text FROM iam.users WHERE email IN ({emails}))"

    def held_by_dead_orders() -> int:
        return int(sql(run, f"SELECT count(*) FROM inventory.reservations r JOIN ({mine}) o USING (order_id) "
                            "WHERE o.status LIKE '%FAILED%' AND r.status IN ('ACTIVE_10M','EXCEPTION_HOLD_30M','COMMITTED')"))

    def live_without_hold() -> int:
        return int(sql(run, f"SELECT count(*) FROM ({mine}) o WHERE o.status NOT LIKE '%FAILED%' AND NOT EXISTS "
                            "(SELECT 1 FROM inventory.reservations r WHERE r.order_id = o.order_id AND r.status IN ('ACTIVE_10M','EXCEPTION_HOLD_30M','COMMITTED'))"))

    def still_pending() -> int:
        return int(sql(run, f"SELECT count(*) FROM ({mine}) o WHERE o.status = 'PENDING'"))

    settled = wait_until(lambda: still_pending() == 0 and held_by_dead_orders() == 0 and live_without_hold() == 0, 240)
    unbacked = live_without_hold()
    per_user = int(sql(run, f"SELECT coalesce(max(n), 0) FROM (SELECT count(*) n FROM orders.orders WHERE user_id IN (SELECT id::text FROM iam.users WHERE email IN ({emails})) GROUP BY user_id) t"))
    double_holds = int(sql(run, f"SELECT count(*) FROM (SELECT r.order_id, r.warehouse_id FROM inventory.reservations r JOIN ({mine}) o USING (order_id) "
                                "WHERE r.status <> 'RELEASED' GROUP BY 1, 2 HAVING count(*) > 1) t"))
    statuses = sql(run, f"SELECT status || '=' || count(*) FROM ({mine}) o GROUP BY status")
    finished = sum(1 for code, _ in replies if code in (200, 201))
    return [
        check("everyRetryAnswered", "all 200/201, or a recorded failed order", f"{finished} of {len(buyers)}; {statuses.split()}", server_errors(replies) == 0),
        check("oneOrderPerKey", "<= 1 order per buyer", per_user, per_user == 1),
        check("noLiveOrderWithoutStock", "0 within 240 s", f"{unbacked}, settled after {settled} s", unbacked == 0),
        check("noStockHeldByFailedOrders", "0", held_by_dead_orders(), held_by_dead_orders() == 0),
        check("noDoubleReservation", "0", double_holds, double_holds == 0),
        check("noOrderLeftPending", "0 within 240 s", still_pending(), still_pending() == 0),
    ]


def interrupted_checkout(run: Run, cut: Callable[[], None], heal: Callable[[], None]):
    stock_up(run)
    buyers = [quoted(run, register(run)) for _ in range(30)]
    keys = [f"cut-{run.run_id}-{index}" for index in range(len(buyers))]
    with concurrent.futures.ThreadPoolExecutor(max_workers=len(buyers)) as pool:
        pending = [pool.submit(order, run, buyers[i], keys[i]) for i in range(len(buyers))]
        time.sleep(run.options.cut_after)
        try:
            cut()
        finally:
            heal()
        first = [future.result() for future in pending]
    failed = sum(1 for code, _ in first if code not in (200, 201))
    return buyers, keys, failed


HOLD_CONFIRMATION = """
CREATE OR REPLACE FUNCTION orders.p28_hold() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(60); RETURN NEW; END $$;
CREATE TRIGGER p28_hold BEFORE UPDATE ON orders.orders FOR EACH ROW
WHEN (OLD.status = 'PENDING' AND NEW.status = 'RESERVED') EXECUTE FUNCTION orders.p28_hold();
"""


def order_crash(run: Run):
    order_service = service("order")
    stock_up(run)
    buyers = [quoted(run, register(run)) for _ in range(30)]
    keys = [f"cut-{run.run_id}-{index}" for index in range(len(buyers))]
    stranded_query = ("SELECT count(*) FROM orders.orders o JOIN inventory.reservations r USING (order_id) "
                      "WHERE o.status = 'PENDING' AND r.status = 'ACTIVE_10M'")
    sql(run, HOLD_CONFIRMATION)
    try:
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(buyers)) as pool:
            pending = [pool.submit(order, run, buyers[i], keys[i]) for i in range(len(buyers))]
            time.sleep(4)
            compose(run, "kill", order_service)
            sql(run, f"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '{setting('ORDER_DATABASE_ROLE', ORDER_DATABASE_ROLE)}'")
            first = [future.result() for future in pending]
        stranded = int(sql(run, stranded_query))
    finally:
        sql(run, "DROP TRIGGER p28_hold ON orders.orders; DROP FUNCTION orders.p28_hold()")
        compose(run, "start", order_service)
    wait_until(lambda: call(run, "GET", "/orders", buyers[0])[0] == 200)
    replayed = order(run, buyers[0], keys[0])
    failed = sum(1 for code, _ in first if code not in (200, 201))
    return {"inFlight": len(buyers), "failedByCrash": failed, "strandedWithStock": stranded,
            "firstReplay": [replayed[0], (replayed[1].get("data") or {}).get("status")]}, [
        check("faultReached", "> 0 orders PENDING with stock reserved", stranded, stranded > 0), *reconcile(run, buyers, keys),
    ]


def network_flap(run: Run):
    checks, metrics = [], {}
    for name in (service("inventory"), service("payment")):
        container = compose(run, "ps", "-q", name).strip()
        network = f"{run.options.project}_default"

        def cut() -> None:
            subprocess.run(["docker", "network", "disconnect", network, container], check=True)
            time.sleep(8)

        def heal() -> None:
            subprocess.run(["docker", "network", "connect", "--alias", name, network, container], check=True)

        buyers, keys, failed = interrupted_checkout(run, cut, heal)
        time.sleep(10)
        metrics[f"{name}.failedDuringCut"] = failed
        found = reconcile(run, buyers, keys)
        attempts = int(sql(run, "SELECT coalesce(max(n), 0) FROM (SELECT count(*) n FROM payments.payment_attempts GROUP BY order_id) t"))
        found.append(check("onePaymentAttemptPerOrder", "<= 1", attempts, attempts <= 1))
        found.insert(0, check("faultReached", "> 0 requests failed", failed, failed > 0))
        checks += [{**item, "name": f"{name}:{item['name']}"} for item in found]
    return metrics, checks


def last_voucher_use(run: Run):
    stock_up(run)
    code = f"P28{uuid.uuid4().hex[:8].upper()}"
    sql(run, f"INSERT INTO orders.voucher_campaigns (voucher_code, name, discount_pct, total_quota, per_customer_limit, status) VALUES ('{code}', 'last use', 10, 1, 1, 'ACTIVE')")
    buyers = [quoted(run, register(run), code) for _ in range(10)]
    results = in_parallel(len(buyers), lambda i: order(run, buyers[i], f"voucher-{run.run_id}-{i}"))
    won = sum(1 for status, _ in results if status == 201)
    used = sql(run, f"SELECT reserved_quota + consumed_quota FROM orders.voucher_campaigns WHERE voucher_code = '{code}'")
    uses = sql(run, f"SELECT count(*) FROM orders.voucher_usages WHERE voucher_code = '{code}' AND state IN {CONSUMED_STATES}")
    errors = server_errors(results)
    return {"buyers": len(buyers), "statuses": sorted(status for status, _ in results)}, [
        check("oneWinner", "1 order", won, won == 1),
        check("quotaNotExceeded", "1 use", f"{used} counted, {uses} usage rows", used == "1" and uses == "1"),
        check("noServerErrors", "0", errors, errors == 0),
    ]


def password_guessing(run: Run):
    victim = register(run)
    one = [call(run, "POST", "/auth/login", body={"email": victim["email"], "password": f"wrong-{i}-password"})[0] for i in range(12)]
    spray = [call(run, "POST", "/auth/login", body={"email": f"nobody{i}.{run.run_id}@example.com", "password": "Summer-2026-password"})[0] for i in range(60)]
    forged = call(run, "POST", "/auth/login", body={"email": victim["email"], "password": "wrong"}, headers={"X-Forwarded-For": "203.0.113.9"})[0]
    return {"oneAccount": one, "sprayStatuses": sorted(set(spray))}, [
        check("oneAccountLimited", "429 after 5 failures", f"{one.count(401)} x 401, {one.count(429)} x 429", one.count(401) <= 5 and one.count(429) > 0),
        check("forgedAddressStillLimited", "429", forged, forged == 429),
        check("sprayFromOneAddressLimited", "429 within 60 accounts", f"{spray.count(429)} x 429", spray.count(429) > 0),
    ]


def foreign_order(run: Run):
    stock_up(run)
    owner, other = quoted(run, register(run)), register(run)
    status, body = order(run, owner, f"own-{run.run_id}")
    if status != 201:
        raise RuntimeError(f"order failed {status} {body.get('code')}")
    order_id = body["data"]["orderId"]
    attempt = f"PAY-{order_id}"
    wait_until(lambda: call(run, "GET", f"/payments/attempts/{attempt}", owner)[0] == 200, 20)
    reads = [f"/orders/{order_id}", f"/orders/{order_id}/tracking", f"/payments/attempts/{attempt}", f"/quotes/{owner['quote']}", f"/users/me/addresses/{owner['address']}"]
    writes = [("POST", f"/orders/{order_id}/cancel", {"reason": "not mine"}),
              ("POST", f"/payments/local/{attempt}/process", {}),
              ("POST", f"/payments/simulator/{attempt}/outcome", {"outcome": "CAPTURED"}),
              ("POST", "/orders", {"quoteId": owner["quote"], "paymentMethod": "PREPAID"})]
    stranger = {f"{method} {path}": call(run, method, path, other, payload, {"Idempotency-Key": uuid.uuid4().hex})[0] for method, path, payload in writes}
    expect(call(run, "POST", f"/payments/local/{attempt}/process", owner, {}), 200, 201, 202)
    wait_until(lambda: call(run, "GET", f"/orders/{order_id}/tracking", owner)[0] == 200)
    control = {path: call(run, "GET", path, owner)[0] for path in reads}
    stranger.update({path: call(run, "GET", path, other)[0] for path in reads})
    listed = expect(call(run, "GET", "/orders", other), 200)
    allowed = {path: status for path, status in stranger.items() if status < 400 or status >= 500}
    reachable = sum(1 for status in control.values() if status == 200)
    final = expect(call(run, "GET", f"/orders/{order_id}", owner), 200)["status"]
    return {"ownerControl": control, "stranger": stranger, "ownerOrderStatusAfter": final}, [
        check("ownerCanRead", "all 5 reads answer 200 to the owner", reachable, reachable == len(reads)),
        check("strangerRefused", "every attempt 4xx", allowed or "all 4xx", not allowed),
        check("strangerListEmpty", "no order id", order_id in json.dumps(listed), order_id not in json.dumps(listed)),
    ]


def trace_failure(run: Run):
    stock_up(run)
    buyer = quoted(run, register(run))
    request_id = f"p28-{uuid.uuid4().hex}"
    compose(run, "stop", service("inventory"))
    try:
        status, body, _ = call(run, "POST", "/orders", buyer, {"quoteId": buyer["quote"], "paymentMethod": "PREPAID"},
                               {"Idempotency-Key": uuid.uuid4().hex, "X-Correlation-ID": request_id})
    finally:
        compose(run, "start", service("inventory"))
    time.sleep(2)
    lines = [line for line in compose(run, "logs", "--no-color", "--since", "2m").splitlines() if request_id in line]
    services = sorted({line.split("|")[0].strip() for line in lines})
    cause = [line for line in compose(run, "logs", "--no-color", "--since", "2m", service("order")).splitlines() if "inventory" in line.lower() and "http method" not in line]
    named = [line for line in lines if "inventory" in line.lower()]
    return {"status": status, "code": body.get("code"), "servicesWithRequestId": services, "causeLines": cause[-3:]}, [
        check("requestFailed", ">= 400", status, status >= 400),
        check("requestIdCrossesServices", "gateway and order service", services, len(services) >= 2),
        check("causeFoundByRequestId", "a line with the request id names the inventory service", len(named), bool(named)),
    ]


def secret_rotation(run: Run):
    buyer = register(run)
    login = call(run, "POST", "/auth/login", body={"email": buyer["email"], "password": buyer["password"]})
    session = expect(login, 200)
    refresh_token = session.get("refreshToken")
    if not refresh_token:
        raise RuntimeError(f"no refresh token in the sign-in body: {sorted(session)}")

    def restart(env: dict[str, str]) -> None:
        compose(run, "up", "-d", "--no-build", "--wait", "--wait-timeout", "600", env=env)
        wait_until(lambda: call(run, "GET", "/products?limit=1")[0] == 200)

    def renew(token: str) -> tuple[int, dict[str, Any]]:
        status, body, _ = call(run, "POST", "/auth/refresh", body={"refreshToken": token})
        return status, body.get("data") or {}

    new_access = {"JWT_ACCESS_SECRET": uuid.uuid4().hex * 2}
    restart(new_access)
    old_access = call(run, "GET", "/carts/me", {"access": session["accessToken"]})[0]
    after_access, renewed = renew(refresh_token)
    restart({**new_access, "JWT_REFRESH_SECRET": uuid.uuid4().hex * 2})
    after_refresh, _ = renew(renewed.get("refreshToken", refresh_token))
    restart({})
    return {"oldAccessToken": old_access}, [
        check("accessRotationKeepsSession", "refresh 200", after_access, after_access == 200),
        check("refreshRotationKeepsSession", "refresh 200", after_refresh, after_refresh == 200),
    ]


SCENARIOS: dict[str, Callable] = {
    "write-path": write_path, "cache-stampede": cache_stampede, "leaks": leaks, "redis-full": redis_full,
    "pool-exhaustion": pool_exhaustion, "consumer-lag": consumer_lag, "order-crash": order_crash,
    "network-flap": network_flap, "last-voucher-use": last_voucher_use, "password-guessing": password_guessing,
    "foreign-order": foreign_order, "trace-failure": trace_failure, "secret-rotation": secret_rotation,
}


def main() -> int:
    parser = argparse.ArgumentParser(description="Phase 28 local reliability scenarios against a disposable Compose stack")
    parser.add_argument("scenarios", nargs="+", choices=SCENARIOS)
    parser.add_argument("--url", required=True)
    parser.add_argument("--compose", required=True, help="docker compose command prefix, including --profile app")
    parser.add_argument("--project", required=True)
    parser.add_argument("--environment", choices=ENVIRONMENTS, default=os.environ.get("RELIABILITY_ENVIRONMENT") or "local")
    parser.add_argument("--rps", type=int, default=10)
    parser.add_argument("--flows", type=float, default=3.0)
    parser.add_argument("--cut-after", type=float, default=1.0)
    parser.set_defaults(report_url=None, commit=None)
    options = parser.parse_args()
    passed = True
    for name in options.scenarios:
        run = Run(options, name)
        reason = refusal(options.environment, options.url, name)
        if reason:
            print(json.dumps({"scenario": name, "status": "SKIPPED", "note": reason}))
            passed = False
            continue
        try:
            metrics, checks = SCENARIOS[name](run)
        except (RuntimeError, OSError, KeyError, StopIteration, subprocess.CalledProcessError) as error:
            print(json.dumps({"scenario": name, "status": "ERROR", "note": str(error) + str(getattr(error, "stderr", "") or "")}))
            passed = False
            continue
        ok = all(item["passed"] for item in checks)
        passed = passed and ok
        print(json.dumps({"scenario": name, "status": "PASSED" if ok else "FAILED", "metrics": metrics, "checks": checks}))
        sys.stdout.flush()
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())
