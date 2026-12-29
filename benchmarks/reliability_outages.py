from __future__ import annotations

import subprocess
import time
import urllib.parse
import uuid
from typing import Any, Callable

from reliability_core import (
    READ_PATH, RECOVERY_LIMIT_SECONDS, FaultNotProven, Run, Traffic, check, http_call, new_buyer, place_order, shell, target_sku, wait_until,
)
from reliability_control import chosen_services, inject, restarted, snapshot
from reliability_faults import Result, healthy_check, read_traffic, recovery_check, wait_healthy
from reliability_profile import port, service
from reliability_proof import compose, require_stopped

OUTBOX_GAUGE = "commercelab_outbox_pending_rows{"
POLL_SECONDS = 1.0
SEARCH_POLL_SECONDS = 3.0
PROBES = 5

Shopper = tuple[dict[str, str], dict[str, str]]


def require(run: Run, *names: str) -> None:
    missing = [f"--{name.replace('_', '-')}" for name in names if not getattr(run.options, name)]
    if missing:
        raise RuntimeError(f"needs {' and '.join(missing)}")


def wait_until(probe: Callable[[], bool], every: float | None = None) -> float | None:
    started = time.perf_counter()
    while time.perf_counter() - started < RECOVERY_LIMIT_SECONDS:
        if probe():
            return round(time.perf_counter() - started, 1)
        time.sleep(min(every or POLL_SECONDS, RECOVERY_LIMIT_SECONDS))
    return None


def service_kill(run: Run) -> Result:
    names = chosen_services(run)
    before = snapshot(run, names)
    victims = {name: next(key for key in before if key[0] == name) for name in names}
    survivors = all(sum(1 for key in before if key[0] == name) > 1 for name in names)
    for name, instance in victims.values():
        inject(run, name, "crash", instance=instance)
    during = read_traffic(run, 5)
    killed = {key: before[key] for key in victims.values()}

    def back() -> bool:
        try:
            return restarted(killed, snapshot(run, names))
        except RuntimeError:
            return False

    waited = wait_until(back)
    recovery = None if waited is None else wait_healthy(run)
    after = read_traffic(run, 5)
    metrics = {**after.metrics(), "failuresDuringRestart": during.failures,
               "recoverySeconds": -1 if recovery is None else waited}
    takeover = [check("otherInstancesTakeOver", "0 failed", during.failures, during.total > 0 and during.failures == 0)]
    return metrics, [
        *(takeover if survivors else []),
        check("processRestarted", "new process", "restarted" if waited is not None else "not observed", waited is not None),
        recovery_check(recovery),
        healthy_check(after),
    ]


Reply = tuple[int, dict[str, Any], float]


def probe_reads(run: Run) -> list[Reply]:
    return [http_call("GET", run.options.url + READ_PATH) for _ in range(PROBES)]


def unavailable(status: int, body: dict[str, Any]) -> bool:
    return status == 503 and body.get("code") == "DEPENDENCY_UNAVAILABLE"


def described(replies: list[Reply]) -> list[str]:
    return sorted({f"{status} {body.get('code', '')}".strip() for status, body, _ in replies})


def reads_503_check(replies: list[Reply]) -> dict[str, Any]:
    return check("readsAnswer503", "503 DEPENDENCY_UNAVAILABLE", described(replies),
                 all(unavailable(status, body) for status, body, _ in replies))


def require_readable(run: Run) -> None:
    status = http_call("GET", run.options.url + READ_PATH)[0]
    if status != 200:
        raise RuntimeError(f"reads must work before the outage, got {status}")


def database_outage(run: Run) -> Result:
    require(run, "database_stop", "database_start", "compose")
    require_readable(run)
    shell(run.options.database_stop)
    try:
        require_stopped(run, service("postgres"))
        during = probe_reads(run)
    finally:
        shell(run.options.database_start)
    recovery = wait_healthy(run)
    after = read_traffic(run, 5)
    return after.metrics(), [reads_503_check(during), recovery_check(recovery), healthy_check(after)]


def while_stopped(run: Run, role: str, observe: Callable[[], Any]) -> Any:
    name = service(role)
    compose(run, "stop", name)
    try:
        require_stopped(run, name)
        return observe()
    finally:
        compose(run, "start", name)


def mongo_outage(run: Run) -> Result:
    during = while_stopped(run, "mongodb", lambda: probe_reads(run))
    recovery = wait_healthy(run)
    after = read_traffic(run, 5)
    return after.metrics(), [reads_503_check(during), recovery_check(recovery), healthy_check(after)]


def search(run: Run, term: str) -> tuple[int, str]:
    query = urllib.parse.urlencode({"q": term, "limit": 5})
    status, body, _ = http_call("GET", f"{run.options.url}/api/v1/products?{query}")
    return status, (body.get("metadata") or {}).get("searchEngine", "")


def search_outage(run: Run) -> Result:
    products = http_call("GET", run.options.url + READ_PATH)[1].get("data") or []
    if not products:
        raise RuntimeError("the catalogue has no product to search for")
    term = products[0]["name"].split()[0]
    baseline = search(run, term)
    if baseline != (200, "opensearch"):
        raise FaultNotProven(f"search was not served by opensearch before the outage: {baseline}")
    browsing, during = while_stopped(run, "opensearch", lambda: (read_traffic(run, 10), search(run, term)))
    recovery = wait_healthy(run)
    returned = wait_until(lambda: search(run, term) == (200, "opensearch"), SEARCH_POLL_SECONDS)
    after = read_traffic(run, 5)
    return {**after.metrics(), "failuresDuringOutage": browsing.failures}, [
        check("searchFallsBack", "200 served by mongodb", f"{during[0]} {during[1]}", during == (200, "mongodb")),
        check("browsingUnaffected", "0 failed", browsing.failures, browsing.total > 0 and browsing.failures == 0),
        check("searchReturns", "200 served by opensearch",
              "never" if returned is None else f"{returned} s", returned is not None),
        recovery_check(recovery),
        healthy_check(after),
    ]


def checkout_recovers(run: Run, sku: str) -> int:
    deadline, attempt, code = time.perf_counter() + RECOVERY_LIMIT_SECONDS, 0, 0
    while code not in (200, 201) and time.perf_counter() < deadline:
        attempt += 1
        try:
            code, _ = place_order(run, new_buyer(run, sku), f"recovered-{run.run_id}-{attempt}")
        except RuntimeError:
            code = 0
        if code not in (200, 201):
            time.sleep(POLL_SECONDS)
    return code


def checkout_outage(run: Run, role: str) -> tuple[Traffic, tuple[int, dict[str, Any]], list[Reply], list[dict[str, Any]]]:
    sku = target_sku(run)
    buyer = new_buyer(run, sku)
    browsing, order, reads = while_stopped(run, role, lambda: (
        read_traffic(run, 10), place_order(run, buyer, f"outage-{run.run_id}"), probe_reads(run)))
    recovery = wait_healthy(run)
    after = read_traffic(run, 5)
    code = checkout_recovers(run, sku)
    status, body = order
    return browsing, order, reads, [
        check("checkoutRefused", "503 DEPENDENCY_UNAVAILABLE", f"{status} {body.get('code', '')}".strip(),
              unavailable(status, body)),
        check("checkoutRecovers", "201", code, code in (200, 201)),
        recovery_check(recovery),
        healthy_check(after),
    ]


def payment_outage(run: Run) -> Result:
    browsing, _, _, checks = checkout_outage(run, "payment")
    return browsing.metrics(), [
        check("browsingUnaffected", "0 failed", browsing.failures, browsing.total > 0 and browsing.failures == 0),
        *checks,
    ]


def stock_unknown(status: int, body: dict[str, Any]) -> bool:
    items = body.get("data") or []
    return status == 200 and bool(items) and all(item.get("availability") == "unknown" for item in items)


def inventory_outage(run: Run) -> Result:
    browsing, _, reads, checks = checkout_outage(run, "inventory")
    return browsing.metrics(), [
        check("readsReportUnknownStock", "200 with availability unknown", described(reads),
              all(stock_unknown(status, body) for status, body, _ in reads)),
        *checks,
    ]


def register_shopper(run: Run) -> Shopper:
    credentials = {"email": f"reliability.{uuid.uuid4().hex}@example.com", "password": f"Rel-{uuid.uuid4().hex}"}
    url = f"{run.options.url}/api/v1/auth/register"
    code, body, _ = http_call("POST", url, {**credentials, "fullName": "Reliability Shopper"})
    if code != 201:
        raise RuntimeError(f"register failed: {code} {body.get('code')}")
    auth = {"Authorization": f"Bearer {body['data']['accessToken']}"}
    code, body, _ = http_call("PUT", f"{run.options.url}/api/v1/carts/me/items/{target_sku(run)}", {"quantity": 1}, auth)
    if code != 200:
        raise RuntimeError(f"cart failed: {code} {body.get('code')}")
    return credentials, auth


def redis_statuses(run: Run, shopper: Shopper) -> tuple[int, int]:
    credentials, auth = shopper
    login, _, _ = http_call("POST", f"{run.options.url}/api/v1/auth/login", credentials)
    cart, _, _ = http_call("GET", f"{run.options.url}/api/v1/carts/me", headers=auth)
    return login, cart


def redis_checks(login: int, cart: int, during: Traffic, recovery: float | None, after: Traffic) -> list[dict[str, Any]]:
    return [
        check("signInFailsClosed", "503", login, login == 503),
        check("cartFailsClosed", "503", cart, cart == 503),
        check("browsingUnaffected", "0 failed", during.failures, during.total > 0 and during.failures == 0),
        recovery_check(recovery),
        healthy_check(after),
    ]


def redis_outage(run: Run) -> Result:
    require(run, "redis_stop", "redis_start")
    shopper = register_shopper(run)
    baseline = redis_statuses(run, shopper)
    if baseline != (200, 200):
        raise RuntimeError(f"sign-in and cart must work before the outage, got {baseline}")
    shell(run.options.redis_stop)
    try:
        during = read_traffic(run, 10)
        login, cart = redis_statuses(run, shopper)
    finally:
        shell(run.options.redis_start)
    recovery = wait_until(lambda: redis_statuses(run, shopper) == (200, 200))
    after = read_traffic(run, 5)
    metrics = {**after.metrics(), "failuresDuringOutage": during.failures,
               "recoverySeconds": -1 if recovery is None else recovery}
    return metrics, redis_checks(login, cart, during, recovery, after)


def outbox_pending(run: Run, name: str, listens: int) -> float:
    text = compose(run, "exec", "-T", name, "wget", "-qO-", f"http://localhost:{listens}/metrics")
    for line in text.splitlines():
        if line.startswith(OUTBOX_GAUGE):
            try:
                return float(line.rsplit(" ", 1)[1])
            except ValueError as error:
                raise RuntimeError(f"unreadable outbox gauge from {name}: {line}") from error
    raise RuntimeError(f"{name} did not report its outbox backlog")


def pending_or_none(run: Run, name: str, listens: int) -> float | None:
    try:
        return outbox_pending(run, name, listens)
    except (RuntimeError, subprocess.CalledProcessError):
        return None


def order_during_outage(run: Run, buyer: tuple[dict[str, str], str]) -> tuple[int, float, float]:
    baseline = outbox_pending(run, service("order"), port("order"))
    code, _ = place_order(run, buyer, f"broker-{run.run_id}")
    observed = [baseline]

    def grew() -> bool:
        value = pending_or_none(run, service("order"), port("order"))
        if value is not None:
            observed.append(value)
        return value is not None and value > baseline

    wait_until(grew)
    return code, baseline, max(observed)


def outboxes_drained(run: Run) -> bool:
    return all(pending_or_none(run, service(role), port(role)) == 0 for role in ("order", "payment"))


def broker_checks(code: int, baseline: float, peak: float, drained: float | None,
                  recovery: float | None, after: Traffic) -> list[dict[str, Any]]:
    return [
        check("checkoutAccepted", "201", code, code in (200, 201)),
        check("backlogGrows", f"> {baseline:.0f} rows", f"{peak:.0f} rows", peak > baseline),
        check("backlogDrains", f"0 rows within {RECOVERY_LIMIT_SECONDS:.0f} s",
              "not drained" if drained is None else f"drained in {drained} s", drained is not None),
        recovery_check(recovery),
        healthy_check(after),
    ]


def broker_outage(run: Run) -> Result:
    require(run, "broker_stop", "broker_start", "compose")
    buyer = new_buyer(run, target_sku(run))
    shell(run.options.broker_stop)
    try:
        code, baseline, peak = order_during_outage(run, buyer)
    finally:
        shell(run.options.broker_start)
    drained = wait_until(lambda: outboxes_drained(run))
    recovery = wait_healthy(run)
    after = read_traffic(run, 5)
    metrics = {**after.metrics(), "backlogPeakRows": peak, "drainSeconds": -1 if drained is None else drained}
    return metrics, broker_checks(code, baseline, peak, drained, recovery, after)
