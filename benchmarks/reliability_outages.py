from __future__ import annotations

import subprocess
import threading
import time
import uuid
from typing import Any, Callable

from reliability_core import (
    READ_PATH, RECOVERY_LIMIT_SECONDS, Run, Traffic, check, drive, http_call, new_buyer, place_order, shell,
)
from reliability_faults import Result, compose, healthy_check, read_traffic, recovery_check, started_at, wait_healthy

ORDER_SERVICE, ORDER_PORT = "order-checkout-service", 8083
PAYMENT_SERVICE, PAYMENT_PORT = "payment-service", 8084
OUTBOX_GAUGE = "commercelab_outbox_pending_rows{"
RESTART_LEAD_SECONDS = 2.0
POLL_SECONDS = 1.0

Shopper = tuple[dict[str, str], dict[str, str]]


def require(run: Run, *names: str) -> None:
    missing = [f"--{name.replace('_', '-')}" for name in names if not getattr(run.options, name)]
    if missing:
        raise RuntimeError(f"needs {' and '.join(missing)}")


def wait_until(probe: Callable[[], bool]) -> float | None:
    started = time.perf_counter()
    while time.perf_counter() - started < RECOVERY_LIMIT_SECONDS:
        if probe():
            return round(time.perf_counter() - started, 1)
        time.sleep(POLL_SECONDS)
    return None


def traffic_through_restart(run: Run) -> Traffic:
    done, failure = threading.Event(), []

    def restart() -> None:
        try:
            time.sleep(RESTART_LEAD_SECONDS)
            shell(run.options.kill_command)
        except (OSError, subprocess.CalledProcessError) as error:
            failure.append(str(error))
        finally:
            done.set()

    worker = threading.Thread(target=restart)
    worker.start()
    traffic = drive(run.options.url + READ_PATH, run.options.rps, 5, until=done.is_set)
    worker.join()
    if failure:
        raise RuntimeError(f"kill command failed: {failure[0]}")
    return traffic


def service_kill(run: Run) -> Result:
    require(run, "kill_command", "compose")
    before = started_at(run)
    during = traffic_through_restart(run)
    recovery = wait_healthy(run)
    restarted = recovery is not None and started_at(run) != before
    after = read_traffic(run, 5)
    metrics = {**after.metrics(), "failuresDuringRestart": during.failures,
               "recoverySeconds": -1 if recovery is None else recovery}
    return metrics, [
        check("processRestarted", "new process", "restarted" if restarted else "not observed", restarted),
        recovery_check(recovery),
        healthy_check(after),
    ]


def register_shopper(run: Run) -> Shopper:
    credentials = {"email": f"reliability.{uuid.uuid4().hex}@example.com", "password": f"Rel-{uuid.uuid4().hex}"}
    url = f"{run.options.url}/api/v1/auth/register"
    code, body, _ = http_call("POST", url, {**credentials, "fullName": "Reliability Shopper"})
    if code != 201:
        raise RuntimeError(f"register failed: {code} {body.get('code')}")
    auth = {"Authorization": f"Bearer {body['data']['accessToken']}"}
    code, body, _ = http_call("PUT", f"{run.options.url}/api/v1/carts/me/items/{run.options.sku}", {"quantity": 1}, auth)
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


def outbox_pending(run: Run, service: str, port: int) -> float:
    text = compose(run, "exec", "-T", service, "wget", "-qO-", f"http://localhost:{port}/metrics")
    for line in text.splitlines():
        if line.startswith(OUTBOX_GAUGE):
            try:
                return float(line.rsplit(" ", 1)[1])
            except ValueError as error:
                raise RuntimeError(f"unreadable outbox gauge from {service}: {line}") from error
    raise RuntimeError(f"{service} did not report its outbox backlog")


def pending_or_none(run: Run, service: str, port: int) -> float | None:
    try:
        return outbox_pending(run, service, port)
    except (RuntimeError, subprocess.CalledProcessError):
        return None


def order_during_outage(run: Run, buyer: tuple[dict[str, str], str]) -> tuple[int, float, float]:
    baseline = outbox_pending(run, ORDER_SERVICE, ORDER_PORT)
    code, _ = place_order(run, buyer, f"broker-{run.run_id}")
    observed = [baseline]

    def grew() -> bool:
        value = pending_or_none(run, ORDER_SERVICE, ORDER_PORT)
        if value is not None:
            observed.append(value)
        return value is not None and value > baseline

    wait_until(grew)
    return code, baseline, max(observed)


def outboxes_drained(run: Run) -> bool:
    services = ((ORDER_SERVICE, ORDER_PORT), (PAYMENT_SERVICE, PAYMENT_PORT))
    return all(pending_or_none(run, service, port) == 0 for service, port in services)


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
    buyer = new_buyer(run, run.options.sku)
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
