"""Resource, release, dependency, data and abuse scenarios for the reliability runner."""

from __future__ import annotations

import argparse
import concurrent.futures
import http.client
import json
import select
import shlex
import socket
import subprocess
import threading
import time
import urllib.parse
from typing import Any, Callable

from reliability_core import (
    READ_PATH, RECOVERY_LIMIT_SECONDS, Run, Traffic, check, drive, http_call, in_parallel,
    new_buyer, place_order, server_errors, traffic_checks,
)

CATALOG = "catalog-pricing-service"
CATALOG_PORT = 8081
COLD_START_LIMIT_SECONDS = 30.0
REDEPLOY_DOWNTIME_LIMIT_SECONDS = 30.0
SLOW_CLIENT_LIMIT_SECONDS = 15.0
OVERSIZED_BYTES = 5 * 1024 * 1024
UPLOAD_CHUNK_BYTES = 64 * 1024
UPLOAD_TIMEOUT_SECONDS = 10.0

Result = tuple[dict[str, float], list[dict[str, Any]]]


def compose(run: Run, *arguments: str) -> str:
    command = [*shlex.split(run.options.compose), *arguments]
    return subprocess.run(command, check=True, capture_output=True, text=True).stdout


def faults_request(run: Run, payload: dict[str, Any] | None = None) -> dict[str, Any]:
    post = f"--post-data={shlex.quote(json.dumps(payload))} " if payload else ""
    script = (
        f'wget -qO- {post}--header="Content-Type: application/json" '
        f'--header="X-Internal-Token: $INTERNAL_SERVICE_TOKEN" http://localhost:{CATALOG_PORT}/internal/faults'
    )
    return json.loads(compose(run, "exec", "-T", CATALOG, "sh", "-c", script))


def inject(run: Run, kind: str, magnitude: int = 1, seconds: int = 1) -> None:
    faults_request(run, {"kind": kind, "magnitude": magnitude, "durationSeconds": seconds})


def started_at(run: Run) -> str:
    return faults_request(run)["startedAt"]


def clear_faults(run: Run) -> None:
    try:
        inject(run, "reset")
    except (subprocess.CalledProcessError, json.JSONDecodeError):
        wait_healthy(run)
        inject(run, "reset")


def wait_healthy(run: Run, path: str = READ_PATH) -> float | None:
    url, started = run.options.url + path, time.perf_counter()
    while time.perf_counter() - started < RECOVERY_LIMIT_SECONDS:
        if all(http_call("GET", url)[0] == 200 for _ in range(5)):
            return round(time.perf_counter() - started, 1)
        time.sleep(1)
    return None


def recovery_check(seconds: float | None, limit: float = RECOVERY_LIMIT_SECONDS) -> dict[str, Any]:
    return check("recovers", f"<= {limit:.0f} s", "never" if seconds is None else f"{seconds} s", seconds is not None and seconds <= limit)


def healthy_check(traffic: Traffic) -> dict[str, Any]:
    return check("healthyAfterwards", "0 failed", traffic.failures, traffic.total > 0 and traffic.failures == 0)


def read_traffic(run: Run, seconds: float) -> Traffic:
    return drive(run.options.url + READ_PATH, run.options.rps, seconds)


def under_fault(run: Run, kind: str, magnitude: int, seconds: int) -> tuple[Traffic, Traffic, bool]:
    before = started_at(run)
    inject(run, kind, magnitude, seconds)
    try:
        during = read_traffic(run, seconds)
    finally:
        clear_faults(run)
    after = read_traffic(run, 5)
    return during, after, started_at(run) != before


def memory_pressure(run: Run) -> Result:
    during, after, restarted = under_fault(run, "memory", 120, 20)
    return during.metrics(), [
        *traffic_checks(during),
        check("noRestart", "same process", "restarted" if restarted else "same process", not restarted),
        healthy_check(after),
    ]


def cpu_saturation(run: Run) -> Result:
    during, after, restarted = under_fault(run, "cpu", 4, 20)
    return during.metrics(), [
        *traffic_checks(during),
        check("noRestart", "same process", "restarted" if restarted else "same process", not restarted),
        healthy_check(after),
    ]


def memory_exhaustion(run: Run) -> Result:
    before = started_at(run)
    inject(run, "memory", 600, 30)
    during = read_traffic(run, 20)
    recovery = wait_healthy(run)
    restarted = recovery is not None and started_at(run) != before
    if not restarted:
        clear_faults(run)
    after = read_traffic(run, 5)
    return {**after.metrics(), "failuresDuringFault": during.failures}, [
        check("killedAndRestarted", "new process", "restarted" if restarted else "still the old process", restarted),
        recovery_check(recovery),
        healthy_check(after),
    ]


def process_crash_loop(run: Run) -> Result:
    recoveries: list[float] = []
    restarts = 0
    for attempt in range(3):
        before = started_at(run)
        inject(run, "crash")
        time.sleep(1)
        recovery = wait_healthy(run)
        if recovery is None:
            break
        recoveries.append(recovery)
        restarts += started_at(run) != before
        run.report("RUNNING", 25 * (attempt + 1))
    after = read_traffic(run, 5)
    slowest = max(recoveries) if len(recoveries) == 3 else None
    return {**after.metrics(), "restarts": restarts}, [
        check("restartsEveryTime", "3 restarts", restarts, restarts == 3),
        recovery_check(slowest),
        healthy_check(after),
    ]


def slow_dependency(run: Run) -> Result:
    inject(run, "latency", 3000, 20)
    try:
        with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
            slow = pool.submit(read_traffic, run, 15)
            bystander = pool.submit(drive, run.options.url + "/health", 5, 15)
            slow_traffic, other = slow.result(), bystander.result()
    finally:
        clear_faults(run)
    after = read_traffic(run, 5)
    metrics = other.metrics()
    return {"slowP95Ms": slow_traffic.metrics()["p95Ms"], "gatewayP95Ms": metrics["p95Ms"]}, [
        check("faultReachedTraffic", ">= 3000 ms", f"{slow_traffic.metrics()['p95Ms']} ms", slow_traffic.metrics()["p95Ms"] >= 3000),
        check("gatewayStaysFast", "<= 500 ms", f"{metrics['p95Ms']} ms", bool(other.latencies) and metrics["p95Ms"] <= 500),
        healthy_check(after),
    ]


def error_burst(run: Run) -> Result:
    inject(run, "errors", 50, 15)
    try:
        during = read_traffic(run, 10)
    finally:
        clear_faults(run)
    recovery = wait_healthy(run)
    after = read_traffic(run, 5)
    return {**after.metrics(), "failuresDuringFault": during.failures}, [
        check("faultReachedTraffic", "> 0 failed", during.failures, during.failures > 0),
        recovery_check(recovery),
        healthy_check(after),
    ]


def dependency_outage(service: str, browsing_must_work: bool, needs_checkout: bool) -> Callable[[Run], Result]:
    def scenario(run: Run) -> Result:
        buyer = new_buyer(run, run.options.sku) if needs_checkout else None
        compose(run, "stop", service)
        try:
            during = read_traffic(run, 10)
        finally:
            compose(run, "start", service)
        recovery = wait_healthy(run)
        after = read_traffic(run, 5)
        checks = [recovery_check(recovery), healthy_check(after)]
        if browsing_must_work:
            checks.append(check("browsingUnaffected", "0 failed", during.failures, during.total > 0 and during.failures == 0))
        if buyer:
            code = 0
            deadline = time.perf_counter() + RECOVERY_LIMIT_SECONDS
            while code not in (200, 201) and time.perf_counter() < deadline:
                code, _ = place_order(run, buyer, f"outage-{run.run_id}")
                time.sleep(2)
            checks.append(check("checkoutRecovers", "201", code, code in (200, 201)))
        return {**after.metrics(), "failuresDuringOutage": during.failures}, checks

    return scenario


def graceful_shutdown(run: Run) -> Result:
    inject(run, "latency", 3000, 30)
    url = run.options.url + READ_PATH
    with concurrent.futures.ThreadPoolExecutor(max_workers=10) as pool:
        pending = [pool.submit(http_call, "GET", url) for _ in range(10)]
        time.sleep(1)
        compose(run, "restart", "-t", "20", CATALOG)
        statuses = [future.result()[0] for future in pending]
    recovery = wait_healthy(run)
    finished = sum(1 for status in statuses if status == 200)
    return {"inFlight": len(statuses), "completed": finished}, [
        check("inFlightCompleted", "10 of 10", f"{finished} of 10", finished == 10),
        recovery_check(recovery),
    ]


def cold_start(run: Run) -> Result:
    compose(run, "restart", CATALOG)
    seconds = wait_healthy(run)
    after = read_traffic(run, 5)
    return {**after.metrics(), "readySeconds": -1 if seconds is None else seconds}, [
        recovery_check(seconds, COLD_START_LIMIT_SECONDS),
        healthy_check(after),
    ]


def redeploy_under_pressure(run: Run) -> Result:
    inject(run, "cpu", 4, 60)
    inject(run, "memory", 120, 60)
    done, failure = threading.Event(), []

    def recreate() -> None:
        try:
            time.sleep(3)
            compose(run, "up", "-d", "--force-recreate", "--no-deps", "--wait", CATALOG)
        except subprocess.CalledProcessError as error:
            failure.append(str(error))
        finally:
            done.set()

    worker = threading.Thread(target=recreate)
    worker.start()
    during = drive(run.options.url + READ_PATH, run.options.rps, 5, until=done.is_set)
    worker.join()
    if failure:
        raise RuntimeError(f"recreate failed: {failure[0]}")
    recovery = wait_healthy(run)
    after = read_traffic(run, 5)
    downtime = round(during.failures / run.options.rps, 1)
    return {**during.metrics(), "estimatedDowntimeSeconds": downtime}, [
        check("downtime", f"<= {REDEPLOY_DOWNTIME_LIMIT_SECONDS:.0f} s", f"{downtime} s", downtime <= REDEPLOY_DOWNTIME_LIMIT_SECONDS),
        recovery_check(recovery),
        healthy_check(after),
    ]


def migration_rerun(run: Run) -> Result:
    done, failure = threading.Event(), []

    def migrate() -> None:
        try:
            subprocess.run(shlex.split(run.options.migrate_command), check=True, capture_output=True, text=True)
        except subprocess.CalledProcessError as error:
            failure.append(str(error))
        finally:
            done.set()

    worker = threading.Thread(target=migrate)
    worker.start()
    during = drive(run.options.url + READ_PATH, run.options.rps, 5, until=done.is_set)
    worker.join()
    return during.metrics(), [
        check("migrationsRerun", "exit 0", "failed" if failure else "exit 0", not failure),
        *traffic_checks(during),
    ]


BACKUP_RESTORE_SCRIPT = """
set -e
count() {
  psql -U postgres -d "$1" -Atc "select (select count(*) from iam.users)||','||(select count(*) from orders.orders)||','||(select count(*) from inventory.stock_items)||','||(select count(*) from payments.goose_db_version)"
}
trap 'dropdb -U postgres --if-exists restore_check; rm -f /tmp/restore_check.dump' EXIT
dropdb -U postgres --if-exists restore_check
pg_dump -U postgres -d commerce_lab --format=custom --file=/tmp/restore_check.dump
createdb -U postgres restore_check
pg_restore -U postgres -d restore_check --exit-on-error /tmp/restore_check.dump
echo "$(count commerce_lab) $(count restore_check)"
"""


def backup_restore(run: Run) -> Result:
    started = time.perf_counter()
    source, restored = compose(run, "exec", "-T", "postgres", "sh", "-c", BACKUP_RESTORE_SCRIPT).split()[-2:]
    seconds = round(time.perf_counter() - started, 1)
    return {"backupAndRestoreSeconds": seconds}, [check("rowCountsMatch", source, restored, source == restored)]


def forged_webhook(run: Run) -> Result:
    buyer = new_buyer(run, run.options.sku)
    code, body = place_order(run, buyer, f"forged-{run.run_id}")
    if code not in (200, 201):
        raise RuntimeError(f"order failed: {code} {body.get('code')}")
    order = body["data"]
    raw = json.dumps({"eventId": f"evt-{run.run_id}", "attemptId": f"PAY-{order['orderId']}", "outcome": "CAPTURED",
                      "amountVnd": order["totalPayableVnd"]}).encode()
    url = f"{run.options.url}/api/v1/payments/webhooks/simulator"
    results = in_parallel(10, lambda _: http_call("POST", url, raw, {"X-Signature": "0" * 64})[:2])
    accepted = sum(1 for status, _ in results if status < 400)
    errors = server_errors(results)
    return {"deliveries": len(results), "accepted": accepted}, [
        check("forgeryRejected", "0 accepted", accepted, accepted == 0),
        check("noServerErrors", "0", errors, errors == 0),
    ]


def forged_tokens(run: Run) -> Result:
    url = f"{run.options.url}/api/v1/admin/orders"
    results = in_parallel(20, lambda i: http_call("GET", url, headers={"Authorization": f"Bearer forged.{i}.token"})[:2])
    refused = sum(1 for status, _ in results if status in (401, 403, 429))
    errors = server_errors(results)
    return {"attempts": len(results), "refused": refused}, [
        check("allRefused", f"{len(results)} refused", refused, refused == len(results)),
        check("noServerErrors", "0", errors, errors == 0),
    ]


def send_until_answered(connection: socket.socket, body: bytes) -> None:
    remaining = memoryview(body)
    while remaining:
        readable, writable, _ = select.select([connection], [connection], [], UPLOAD_TIMEOUT_SECONDS)
        if readable or not writable:
            return
        try:
            remaining = remaining[connection.send(remaining[:UPLOAD_CHUNK_BYTES]):]
        except (BrokenPipeError, ConnectionResetError):
            return


def upload_status(url: str, body: bytes) -> int:
    target = urllib.parse.urlsplit(url)
    secure = target.scheme == "https"
    factory = http.client.HTTPSConnection if secure else http.client.HTTPConnection
    connection = factory(target.hostname, target.port, timeout=UPLOAD_TIMEOUT_SECONDS)
    try:
        connection.putrequest("POST", target.path)
        connection.putheader("Content-Type", "application/json")
        connection.putheader("Content-Length", str(len(body)))
        connection.endheaders()
        send_until_answered(connection.sock, body)
        return connection.getresponse().status
    except (http.client.HTTPException, OSError):
        return 0
    finally:
        connection.close()


def oversized_body(run: Run) -> Result:
    raw = json.dumps({"email": "a@example.com", "password": "x" * OVERSIZED_BYTES}).encode()
    status = upload_status(f"{run.options.url}/api/v1/auth/login", raw)
    after = read_traffic(run, 3)
    return {"bytes": len(raw)}, [
        check("rejected", "413", status, status == 413),
        healthy_check(after),
    ]


def slow_clients(run: Run) -> Result:
    target = urllib.parse.urlsplit(run.options.url)
    connections = [socket.create_connection((target.hostname, target.port), timeout=SLOW_CLIENT_LIMIT_SECONDS) for _ in range(100)]
    try:
        for connection in connections:
            connection.sendall(b"GET /health HTTP/1.1\r\nHost: slow\r\n")
        during = read_traffic(run, 5)
        deadline, closed = time.perf_counter() + SLOW_CLIENT_LIMIT_SECONDS, 0
        for connection in connections:
            connection.settimeout(max(0.1, deadline - time.perf_counter()))
            try:
                while connection.recv(4096):
                    pass
                closed += 1
            except TimeoutError:
                pass
            except ConnectionError:
                closed += 1
    finally:
        for connection in connections:
            connection.close()
    return {**during.metrics(), "stalledConnections": len(connections), "closedByServer": closed}, [
        *traffic_checks(during),
        check("stalledConnectionsClosed", f"100 within {SLOW_CLIENT_LIMIT_SECONDS:.0f} s", closed, closed == len(connections)),
    ]


FAULT_SCENARIOS: dict[str, Callable[[Run], Result]] = {
    "memory-pressure": memory_pressure,
    "memory-exhaustion": memory_exhaustion,
    "cpu-saturation": cpu_saturation,
    "process-crash-loop": process_crash_loop,
    "slow-dependency": slow_dependency,
    "error-burst": error_burst,
    "payment-outage": dependency_outage("payment-service", True, True),
    "inventory-outage": dependency_outage("inventory-warehouse-service", False, True),
    "mongo-outage": dependency_outage("mongodb", False, False),
    "search-outage": dependency_outage("opensearch", True, False),
    "graceful-shutdown": graceful_shutdown,
    "cold-start": cold_start,
    "redeploy-under-pressure": redeploy_under_pressure,
    "migration-rerun": migration_rerun,
    "backup-restore": backup_restore,
    "forged-webhook": forged_webhook,
    "forged-tokens": forged_tokens,
    "oversized-body": oversized_body,
    "slow-clients": slow_clients,
}

NEEDS_COMPOSE = (
    "memory-pressure", "memory-exhaustion", "cpu-saturation", "process-crash-loop", "slow-dependency", "error-burst",
    "payment-outage", "inventory-outage", "mongo-outage", "search-outage", "graceful-shutdown", "cold-start",
    "redeploy-under-pressure", "backup-restore",
)


def requirements_of(options: argparse.Namespace) -> dict[str, bool]:
    return {
        **{scenario_id: bool(options.compose) for scenario_id in NEEDS_COMPOSE},
        "migration-rerun": bool(options.migrate_command),
    }
