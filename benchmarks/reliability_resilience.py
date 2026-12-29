from __future__ import annotations

import concurrent.futures
import os
import re
import shlex
import socket
import ssl
import subprocess
import time
import urllib.parse
from typing import Any

from reliability_core import (
    READ_PATH, RECOVERY_LIMIT_SECONDS, FaultNotProven, Run, check, drive, http_call, new_buyer, place_order, sign_up,
    target_sku, wait_until,
)
from reliability_faults import Result, healthy_check, read_traffic, recovery_check, wait_healthy
from reliability_orchestrator import stack, uses_kubernetes
from reliability_profile import is_loopback, service, setting

UPSTREAM_TIMEOUT_SECONDS = "30"
HUNG_ANSWER_MARGIN_SECONDS = 2.0
HUNG_CLIENT_MARGIN_SECONDS = 5.0
HUNG_REQUESTS = 5
CERTIFICATE_MINIMUM_DAYS = 14
DISK_MAXIMUM_USED_PCT = 85
DISK_MINIMUM_FREE_GB = 2.0
SECONDS_PER_DAY = 86400
KIB_PER_GB = 1024 * 1024
POISON_TOPIC = "commercelab.order.events"
POISON_GROUP = "ledger-reconciliation-service-pos"
ORDER_DATABASE_ROLE = "order_svc_user"


def config_preflight(run: Run) -> Result:
    url, environment = run.options.url, run.options.environment
    health = http_call("GET", f"{url}/health")[0]
    reads = http_call("GET", url + READ_PATH)[0]
    anonymous = http_call("GET", f"{url}/api/v1/admin/orders")[0]
    _, faults, _ = http_call("GET", f"{url}/internal/faults")
    checks = [
        check("gatewayHealthy", "200", health, health == 200),
        check("catalogueReadable", "200", reads, reads == 200),
        check("adminNeedsSignIn", "401", anonymous, anonymous == 401),
    ]
    if environment != "local":
        secure = urllib.parse.urlsplit(url).scheme == "https"
        reporting = bool(run.options.report_url and os.environ.get("INTERNAL_SERVICE_TOKEN"))
        checks += [
            check("httpsTarget", "https", url, secure),
            check("publicTarget", "not a loopback address", url, not is_loopback(url)),
            check("reportingConfigured", "report URL and token set", reporting, reporting),
        ]
    if environment == "production":
        code = faults.get("code", "")
        checks.append(check("faultInjectionOff", "no fault injection endpoint", code or "none",
                            code != "INTERNAL_AUTH_REQUIRED"))
    return {}, checks


def certificate_targets(run: Run) -> list[tuple[str, int]]:
    target = urllib.parse.urlsplit(run.options.url)
    named = [f"{target.hostname}:{target.port or 443}"] if target.scheme == "https" else []
    named += [item.strip() for item in (run.options.tls_hosts or "").split(",") if item.strip()]
    pairs = [(host, int(port or 443)) for host, _, port in (name.partition(":") for name in named)]
    return list(dict.fromkeys(pairs))


def certificate_expiry_seconds(host: str, port: int) -> float:
    context = ssl.create_default_context()
    with socket.create_connection((host, port), timeout=10) as connection:
        with context.wrap_socket(connection, server_hostname=host) as secured:
            return float(ssl.cert_time_to_seconds(secured.getpeercert()["notAfter"]))


def certificate_expiry(run: Run) -> Result:
    checks, metrics = [], {}
    for host, port in certificate_targets(run):
        name = f"{host}:{port}"
        expected = f"trusted, >= {CERTIFICATE_MINIMUM_DAYS} days left"
        try:
            days = int((certificate_expiry_seconds(host, port) - time.time()) // SECONDS_PER_DAY)
        except ssl.SSLCertVerificationError as error:
            checks.append(check(f"certificate:{name}", expected, str(error), False))
            continue
        metrics[f"{name}.daysLeft"] = days
        checks.append(check(f"certificate:{name}", expected, f"{days} days left", days >= CERTIFICATE_MINIMUM_DAYS))
    if not checks:
        raise FaultNotProven("no certificate was examined")
    return metrics, checks


def disk_report(run: Run) -> str:
    if run.options.disk_command or not uses_kubernetes(run):
        return subprocess.run(shlex.split(run.options.disk_command), check=True, capture_output=True, text=True,
                              timeout=30).stdout
    return stack(run).execute(service("postgres"), "df", "-Pk", "/", "/var/lib/postgresql/data")


def disk_space(run: Run) -> Result:
    output = disk_report(run)
    checks, metrics = [], {}
    for line in output.splitlines()[1:]:
        columns = line.split(None, 5)
        if len(columns) < 6 or not columns[1].isdigit() or int(columns[1]) == 0:
            continue
        used, free = int(columns[4].rstrip("%")), round(int(columns[3]) / KIB_PER_GB, 1)
        mount = columns[5]
        metrics[f"{mount}.usedPct"] = used
        checks.append(check(f"space:{mount}", f"<= {DISK_MAXIMUM_USED_PCT}% used and >= {DISK_MINIMUM_FREE_GB} GB free",
                            f"{used}% used, {free} GB free",
                            used <= DISK_MAXIMUM_USED_PCT and free >= DISK_MINIMUM_FREE_GB))
    if not checks:
        raise FaultNotProven(f"the disk command printed no filesystem: {output[:200]!r}")
    return metrics, checks


def hung_upstream(run: Run) -> Result:
    name, url = service("catalog"), run.options.url
    upstream = float(setting("UPSTREAM_TIMEOUT", UPSTREAM_TIMEOUT_SECONDS))
    limit_ms = (upstream + HUNG_ANSWER_MARGIN_SECONDS) * 1000
    baseline = http_call("GET", url + READ_PATH)[0]
    if baseline != 200:
        raise RuntimeError(f"the catalogue must answer before it is paused, got {baseline}")
    target = stack(run)
    target.pause(name)
    try:
        target.require_paused(name)
        with concurrent.futures.ThreadPoolExecutor(max_workers=HUNG_REQUESTS) as pool:
            replies = list(pool.map(lambda _: http_call("GET", url + READ_PATH, timeout=upstream + HUNG_CLIENT_MARGIN_SECONDS),
                                    range(HUNG_REQUESTS)))
        gateway = http_call("GET", f"{url}/health")[0]
    finally:
        target.unpause(name)
    recovery = wait_healthy(run)
    after = read_traffic(run, 5)
    statuses = sorted({status for status, _, _ in replies})
    slowest = round(max(elapsed for _, _, elapsed in replies))
    bounded = all(status in (502, 503, 504) and elapsed <= limit_ms for status, _, elapsed in replies)
    return {**after.metrics(), "slowestHungAnswerMs": slowest}, [
        check("hungRequestsAnswered", f"502/503/504 within {limit_ms:.0f} ms",
              f"{statuses}, slowest {slowest} ms (0 = client gave up)", bounded),
        check("gatewayStillAnswers", "200", gateway, gateway == 200),
        recovery_check(recovery),
        healthy_check(after),
    ]


def sql(run: Run, statement: str) -> str:
    return stack(run).execute(service("postgres"), "psql", "-U", setting("DATABASE_SUPERUSER", "postgres"),
                              "-d", setting("DATABASE", "commerce_lab"), "-v", "ON_ERROR_STOP=1", "-Atc", statement).strip()


def role_refused(run: Run, role: str) -> bool:
    try:
        stack(run).execute(service("postgres"), "psql", "-U", role, "-d", setting("DATABASE", "commerce_lab"),
                           "-Atc", "SELECT 1")
    except subprocess.CalledProcessError as error:
        return "too many connections" in (error.stderr or "")
    return False


def connection_exhaustion(run: Run) -> Result:
    role, url = setting("ORDER_DATABASE_ROLE", ORDER_DATABASE_ROLE), run.options.url
    auth = sign_up(run)

    def orders() -> tuple[int, dict[str, Any], float]:
        return http_call("GET", f"{url}/api/v1/orders", headers=auth)

    baseline = orders()[0]
    if baseline != 200:
        raise RuntimeError(f"the order list must answer before the fault, got {baseline}")
    limit = int(sql(run, f"SELECT rolconnlimit FROM pg_roles WHERE rolname = '{role}'"))
    try:
        sql(run, f"ALTER ROLE {role} CONNECTION LIMIT 0")
        sql(run, f"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '{role}'")
        if not role_refused(run, role):
            raise FaultNotProven(f"{role} could still open a database connection")
        replies = [orders() for _ in range(5)]
        browsing = drive(url + READ_PATH, run.options.rps, 5)
    finally:
        sql(run, f"ALTER ROLE {role} CONNECTION LIMIT {limit}")
    recovered = wait_until(lambda: orders()[0] == 200, RECOVERY_LIMIT_SECONDS)
    seen = sorted({f"{status} {body.get('code', '')}".strip() for status, body, _ in replies})
    return browsing.metrics(), [
        check("ordersAnswer503", "503 DEPENDENCY_UNAVAILABLE", seen,
              all(status == 503 and body.get("code") == "DEPENDENCY_UNAVAILABLE" for status, body, _ in replies)),
        check("browsingUnaffected", "0 failed", browsing.failures, browsing.total > 0 and browsing.failures == 0),
        recovery_check(recovered),
    ]


def rpk(run: Run, *arguments: str) -> str:
    return stack(run).execute(service("redpanda"), "rpk", *arguments, "--brokers", setting("BROKERS", "redpanda:9092"))


def committed_offset(run: Run, group: str, topic: str, partition: str) -> int:
    for line in rpk(run, "group", "describe", group).splitlines():
        columns = line.split()
        if columns[:2] == [topic, partition] and len(columns) > 2 and columns[2].isdigit():
            return int(columns[2])
    return -1


def poison_message(run: Run) -> Result:
    topic, group = setting("POISON_TOPIC", POISON_TOPIC), setting("POISON_GROUP", POISON_GROUP)
    buyer = new_buyer(run, target_sku(run))
    produced = stack(run).execute(service("redpanda"), "sh", "-c",
                                  f"echo 'poison-{run.run_id}' | rpk topic produce {shlex.quote(topic)} "
                                  f"--brokers {shlex.quote(setting('BROKERS', 'redpanda:9092'))}")
    written = re.search(r"partition (\d+) at offset (\d+)", produced)
    if not written:
        raise FaultNotProven(f"the poison message was not written: {produced.strip()!r}")
    partition, offset = written.group(1), int(written.group(2))
    code, _ = place_order(run, buyer, f"poison-{run.run_id}")
    moved = wait_until(lambda: committed_offset(run, group, topic, partition) > offset + 1, RECOVERY_LIMIT_SECONDS)
    committed = committed_offset(run, group, topic, partition)
    parked = f"PARKED {topic} offset {offset} in "
    logged = parked in stack(run).logs(service("ledger"), "5m")
    return {"poisonOffset": offset, "committedOffset": committed}, [
        check("laterOrderAccepted", "201", code, code == 201),
        check("consumerContinues", f"{group} commits past offset {offset + 1}", committed, moved is not None),
        check("poisonLogged", "the parked offset is in the consumer log", logged, logged),
    ]


RESILIENCE_SCENARIOS = {
    "config-preflight": config_preflight,
    "certificate-expiry": certificate_expiry,
    "disk-space": disk_space,
    "hung-upstream": hung_upstream,
    "connection-exhaustion": connection_exhaustion,
    "poison-message": poison_message,
}
