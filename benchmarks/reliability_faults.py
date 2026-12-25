"""Resource, release, dependency, data and abuse scenarios for the reliability runner."""

from __future__ import annotations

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
import uuid
from typing import Any, Callable

from reliability_core import (
    READ_PATH, RECOVERY_LIMIT_SECONDS, FaultNotProven, Run, Traffic, check, drive, http_call, in_parallel,
    new_buyer, place_order, server_errors, sign_up, target_sku, traffic_checks,
)
from reliability_large_data import token
from reliability_profile import port, service, setting
from reliability_proof import compose, require_stopped, state
COLD_START_LIMIT_SECONDS = 30.0
REDEPLOY_DOWNTIME_LIMIT_SECONDS = 30.0
SLOW_CLIENT_LIMIT_SECONDS = 15.0
SLOW_DELAY_MS = 3000
OVERSIZED_BYTES = 5 * 1024 * 1024
UPLOAD_CHUNK_BYTES = 64 * 1024
UPLOAD_TIMEOUT_SECONDS = 10.0

Result = tuple[dict[str, float], list[dict[str, Any]]]


def faults_request(run: Run, payload: dict[str, Any] | None = None) -> dict[str, Any]:
    post = f"--post-data={shlex.quote(json.dumps(payload))} " if payload else ""
    script = (
        f'wget -qO- {post}--header="Content-Type: application/json" '
        f'--header="X-Internal-Token: $INTERNAL_SERVICE_TOKEN" http://localhost:{port("catalog")}/internal/faults'
    )
    return json.loads(compose(run, "exec", "-T", service("catalog"), "sh", "-c", script))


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
    auth = sign_up(run)
    bystander_url = f"{run.options.url}/api/v1/users/me/addresses"
    inject(run, "latency", SLOW_DELAY_MS, 20)
    try:
        with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
            slow = pool.submit(read_traffic, run, 15)
            bystander = pool.submit(drive, bystander_url, 5, 15, headers=auth)
            slow_p95, other = slow.result().metrics()["p95Ms"], bystander.result()
    finally:
        clear_faults(run)
    if slow_p95 < SLOW_DELAY_MS:
        raise FaultNotProven(f"the {SLOW_DELAY_MS} ms delay never reached traffic: p95 {slow_p95} ms")
    after = read_traffic(run, 5)
    metrics = other.metrics()
    return {"slowP95Ms": slow_p95, "bystanderP95Ms": metrics["p95Ms"]}, [
        check("otherServiceStaysFast", "0 failed, p95 <= 500 ms", f"{other.failures} failed, {metrics['p95Ms']} ms",
              bool(other.latencies) and other.failures == 0 and metrics["p95Ms"] <= 500),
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


def graceful_shutdown(run: Run) -> Result:
    inject(run, "latency", 3000, 30)
    url = run.options.url + READ_PATH
    with concurrent.futures.ThreadPoolExecutor(max_workers=10) as pool:
        pending = [pool.submit(http_call, "GET", url) for _ in range(10)]
        time.sleep(1)
        compose(run, "restart", "-t", "20", service("catalog"))
        statuses = [future.result()[0] for future in pending]
    recovery = wait_healthy(run)
    finished = sum(1 for status in statuses if status == 200)
    return {"inFlight": len(statuses), "completed": finished}, [
        check("inFlightCompleted", "10 of 10", f"{finished} of 10", finished == 10),
        recovery_check(recovery),
    ]


def cold_start(run: Run) -> Result:
    name = service("catalog")
    before = state(run, name)["StartedAt"]
    compose(run, "stop", name)
    try:
        require_stopped(run, name)
    finally:
        started = time.perf_counter()
        compose(run, "start", name)
    healthy = wait_healthy(run)
    seconds = None if healthy is None else round(time.perf_counter() - started, 1)
    if state(run, name)["StartedAt"] == before:
        raise FaultNotProven(f"{name} kept the same process, so nothing started cold")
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
            compose(run, "up", "-d", "--force-recreate", "--no-deps", "--wait", service("catalog"))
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


ROW_COUNTS_SQL = (
    "string_agg(format('%s.%s=%s', schemaname, tablename, (xpath('/row/c/text()', query_to_xml("
    "format('select count(*) as c from %I.%I', schemaname, tablename), false, true, '')))[1]::text), "
    "',' ORDER BY schemaname, tablename) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')"
)


def backup_restore_script() -> str:
    user = shlex.quote(setting("DATABASE_SUPERUSER", "postgres"))
    database = shlex.quote(setting("DATABASE", "commerce_lab"))
    return f"""
set -e
trap 'dropdb -U {user} --if-exists restore_check; rm -f /tmp/restore_check.dump' EXIT
dropdb -U {user} --if-exists restore_check
rm -f /tmp/restore_check.dump
psql -U {user} -d {database} -v ON_ERROR_STOP=1 -At <<'SQL'
BEGIN ISOLATION LEVEL REPEATABLE READ;
SELECT pg_export_snapshot() AS snapshot \\gset
\\setenv SNAPSHOT :snapshot
\\! pg_dump -U {user} -d {database} --snapshot="$SNAPSHOT" --format=custom --file=/tmp/restore_check.dump
SELECT 'source=' || {ROW_COUNTS_SQL};
COMMIT;
SQL
createdb -U {user} restore_check
pg_restore -U {user} -d restore_check --exit-on-error /tmp/restore_check.dump
psql -U {user} -d restore_check -v ON_ERROR_STOP=1 -At <<'SQL'
SELECT 'restored=' || {ROW_COUNTS_SQL};
SQL
"""


def row_counts(output: str, label: str) -> dict[str, int]:
    for line in output.splitlines():
        if line.startswith(f"{label}="):
            pairs = (item.rsplit("=", 1) for item in line.split("=", 1)[1].split(",") if item)
            return {table: int(count) for table, count in pairs}
    raise RuntimeError(f"the restore check printed no {label} row counts")


def backup_restore(run: Run) -> Result:
    started = time.perf_counter()
    output = compose(run, "exec", "-T", service("postgres"), "sh", "-c", backup_restore_script())
    seconds = round(time.perf_counter() - started, 1)
    source, restored = row_counts(output, "source"), row_counts(output, "restored")
    rows = sum(source.values())
    if rows == 0:
        raise FaultNotProven("the database holds no rows, so a restore of it proves nothing")
    differences = {table: f"{source.get(table)}->{restored.get(table)}"
                   for table in {*source, *restored} if source.get(table) != restored.get(table)}
    return {"backupAndRestoreSeconds": seconds, "tables": len(source), "rows": rows}, [
        check("rowCountsMatch", f"{len(source)} tables identical", differences or "identical", not differences),
    ]


def payment_status(run: Run, auth: dict[str, str], order_id: str) -> str:
    code, body, _ = http_call("GET", f"{run.options.url}/api/v1/orders/{order_id}", headers=auth)
    if code != 200:
        raise RuntimeError(f"cannot read order {order_id}: {code} {body.get('code')}")
    return body["data"]["paymentStatus"]


def forged_webhook(run: Run) -> Result:
    order, auth, paid_before = None, {}, ""
    attempt, amount = f"PAY-forged-{run.run_id}"[:64], 1
    if run.options.environment != "production":
        buyer = new_buyer(run, target_sku(run))
        code, body = place_order(run, buyer, f"forged-{run.run_id}")
        if code not in (200, 201):
            raise RuntimeError(f"order failed: {code} {body.get('code')}")
        order, auth = body["data"], buyer[0]
        attempt, amount = f"PAY-{order['orderId']}", order["totalPayableVnd"]
        paid_before = payment_status(run, auth, order["orderId"])
    raw = json.dumps({"eventId": f"evt-{run.run_id}", "attemptId": attempt, "outcome": "CAPTURED", "amountVnd": amount}).encode()
    url = f"{run.options.url}/api/v1/payments/webhooks/simulator"
    results = in_parallel(10, lambda _: http_call("POST", url, raw, {"X-Signature": "0" * 64})[:2])
    accepted = sum(1 for status, _ in results if 200 <= status < 400)
    errors = server_errors([item for item in results if item[0] != 0])
    rejected = sum(1 for status, body in results if status == 401 and body.get("code") == "INVALID_SIGNATURE")
    unreached = [status for status, body in results
                 if status in (0, 404, 429) or (status == 401 and body.get("code") != "INVALID_SIGNATURE")]
    if unreached and not accepted and not errors:
        raise FaultNotProven(f"forged deliveries never reached the signature check: {sorted(set(unreached))}")
    seen = sorted({f"{status} {body.get('code', '')}".strip() for status, body in results})
    checks = [
        check("forgeryRejected", "401 INVALID_SIGNATURE for every delivery", seen, rejected == len(results)),
        check("noServerErrors", "0", errors, errors == 0),
    ]
    if order:
        paid_after = payment_status(run, auth, order["orderId"])
        checks.append(check("orderStillUnpaid", paid_before, paid_after, paid_after == paid_before))
    return {"deliveries": len(results), "accepted": accepted}, checks


def forged_tokens(run: Run) -> Result:
    url = f"{run.options.url}/api/v1/admin/orders"
    wrongly_signed = token(uuid.uuid4().hex, "usr-forged", "OPS_MGR")
    results = in_parallel(20, lambda i: http_call(
        "GET", url, headers={"Authorization": f"Bearer {wrongly_signed if i % 2 else f'forged.{i}.token'}"})[:2])
    accepted = sum(1 for status, _ in results if 200 <= status < 400)
    refused = sum(1 for status, _ in results if status == 401)
    errors = server_errors([item for item in results if item[0] != 0])
    inconclusive = sorted({status for status, _ in results if status in (0, 404, 429)})
    if inconclusive and not accepted and not errors:
        raise FaultNotProven(f"some forged tokens were never verified: {inconclusive}")
    return {"attempts": len(results), "refused": refused}, [
        check("allRefused", f"{len(results)} x 401", sorted({status for status, _ in results}), refused == len(results)),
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
    "graceful-shutdown", "cold-start", "redeploy-under-pressure", "backup-restore",
)
