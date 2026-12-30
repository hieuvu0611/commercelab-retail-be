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
from typing import Any, Callable

from reliability_core import (
    READ_PATH, Run, base_rate, check, drive, http_call, in_parallel,
    new_buyer, place_order, server_errors, shell, target_sku, traffic_checks, Traffic, Unsupported,
)
from reliability_faults import FAULT_SCENARIOS, NEEDS_CONTROL
from reliability_orchestrator import stack, uses_kubernetes
from reliability_outages import (
    broker_outage, database_outage, inventory_outage, mongo_outage, payment_outage, redis_outage, search_outage,
    service_kill,
)
from reliability_profile import ENVIRONMENTS, refusal, service
from reliability_release import RELEASE_SCENARIOS
from reliability_resilience import RESILIENCE_SCENARIOS, certificate_targets, sql
from reliability_workload import WORKLOAD_SCENARIOS

STATUSES = ("PASSED", "FAILED", "ERROR", "SKIPPED")
ROLLED_ROLES = ("gateway", "catalog")
ORCHESTRATED = (
    "graceful-shutdown", "cold-start", "redeploy-under-pressure", "backup-restore", "mongo-outage", "search-outage",
    "payment-outage", "inventory-outage", "hung-upstream", "connection-exhaustion", "poison-message",
    "migration-compatibility",
)
OUTAGE_COMMANDS = {
    "database-outage": ("database_stop", "database_start"),
    "redis-outage": ("redis_stop", "redis_start"),
    "broker-outage": ("broker_stop", "broker_start"),
}
CONTENTION_SQL = (
    "SELECT sku_id || ' ' || SUM(on_hand - unsellable - reserved - committed) FROM inventory.stock_items "
    "GROUP BY sku_id HAVING SUM(on_hand - unsellable - reserved - committed) > 0 AND COUNT(*) FILTER "
    "(WHERE warehouse_id <> 'WH-HCM-01' AND on_hand - unsellable - reserved - committed > 0) = 0 "
    "ORDER BY SUM(on_hand - unsellable - reserved - committed), sku_id LIMIT 1"
)

def load_profile(run: Run, stages: list[tuple[int, float]]) -> tuple[dict[str, float], list[dict[str, Any]]]:
    combined = Traffic()
    for index, (rps, seconds) in enumerate(stages):
        stage = drive(run.options.url + READ_PATH, rps, seconds)
        combined.latencies += stage.latencies
        combined.failures += stage.failures
        combined.total += stage.total
        combined.rate_limited += stage.rate_limited
        combined.seconds += stage.seconds
        run.report("RUNNING", int(100 * (index + 1) / (len(stages) + 1)), combined.metrics())
    return combined.metrics(), traffic_checks(combined)


def step_load(run: Run):
    rps, seconds = base_rate(run), (run.params.get("durationSeconds") or 60) / 3
    return load_profile(run, [(rps, seconds), (rps * 2, seconds), (rps * 4, seconds)])


def spike(run: Run):
    rps, seconds = base_rate(run), (run.params.get("durationSeconds") or 45) / 3
    return load_profile(run, [(rps, seconds), (rps * 10, seconds), (rps, seconds)])


def soak(run: Run):
    requested = run.params.get("durationSeconds")
    slices = max(1, requested // 60 if requested else run.options.soak_minutes)
    return load_profile(run, [(base_rate(run), 60)] * slices)


def breakpoint_search(run: Run):
    highest, metrics, rps = 0, {}, base_rate(run)
    for level in range(6):
        traffic = drive(run.options.url + READ_PATH, rps, 15)
        if not all(item["passed"] for item in traffic_checks(traffic)):
            break
        highest, metrics, rps = rps, traffic.metrics(), rps * 2
        run.report("RUNNING", int(100 * (level + 1) / 7), metrics)
    return {**metrics, "highestPassingRps": highest}, [
        check("sustainedRps", f">= {base_rate(run)} rps", f"{highest} rps", highest >= base_rate(run))
    ]


def contention_target(run: Run) -> tuple[str | None, int | None]:
    options = run.options
    if options.contention_query:
        output = subprocess.run(shlex.split(options.contention_query), check=True, capture_output=True, text=True).stdout.split()
    elif (options.contention_sku and options.contention_stock is not None) or not uses_kubernetes(run):
        return options.contention_sku, options.contention_stock
    else:
        output = sql(run, CONTENTION_SQL).split()
    if len(output) != 2:
        raise RuntimeError("no SKU with available stock was found")
    return output[0], int(output[1])


def last_item_contention(run: Run):
    sku, stock = contention_target(run)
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
    buyer = new_buyer(run, target_sku(run))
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
    buyer = new_buyer(run, target_sku(run))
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


def zero_downtime_deploy(run: Run):
    command = run.options.deploy_command
    if not command and not uses_kubernetes(run):
        raise RuntimeError("needs --deploy-command (for example a rolling restart) or --kubectl")
    done, failure = threading.Event(), []

    def roll_out() -> None:
        if command:
            shell(command)
            return
        target = stack(run)
        for role in ROLLED_ROLES:
            target.recreate(service(role))

    def deploy() -> None:
        try:
            time.sleep(5)
            roll_out()
            time.sleep(5)
        except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
            failure.append(f"{error} {getattr(error, 'stderr', '') or ''}".strip())
        finally:
            done.set()

    with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
        worker = pool.submit(deploy)
        traffic = drive(run.options.url + READ_PATH, run.options.rps, 10, until=done.is_set)
        worker.result()
    if failure:
        raise RuntimeError(f"deploy command failed: {failure[0]}")
    return traffic.metrics(), [check("zeroFailedRequests", "0 failed", traffic.failures, traffic.total > 0 and traffic.failures == 0)]


SCENARIOS: dict[str, Callable[[Run], tuple[dict[str, float], list[dict[str, Any]]]]] = {
    "step-load": step_load,
    "spike": spike,
    "soak": soak,
    "breakpoint": breakpoint_search,
    "last-item-contention": last_item_contention,
    "duplicate-checkout": duplicate_checkout,
    "duplicate-webhook": duplicate_webhook,
    "zero-downtime-deploy": zero_downtime_deploy,
    "service-kill": service_kill,
    "database-outage": database_outage,
    "redis-outage": redis_outage,
    "broker-outage": broker_outage,
    "mongo-outage": mongo_outage,
    "search-outage": search_outage,
    "payment-outage": payment_outage,
    "inventory-outage": inventory_outage,
    **FAULT_SCENARIOS,
    **RESILIENCE_SCENARIOS,
    **RELEASE_SCENARIOS,
    **WORKLOAD_SCENARIOS,
}


def flags(options: argparse.Namespace, *names: str) -> list[str]:
    return [f"--{name.replace('_', '-')}" for name in names if not getattr(options, name, None)]


def orchestrator_flags(options: argparse.Namespace) -> list[str]:
    configured = [bool(getattr(options, name, None)) for name in ("compose", "kubectl")]
    if all(configured):
        return ["only one of --compose or --kubectl"]
    return [] if any(configured) else ["--compose or --kubectl"]


def command_or_cluster(options: argparse.Namespace, flag: str) -> list[str]:
    if getattr(options, flag, None):
        return []
    if not getattr(options, "kubectl", None):
        return [f"--{flag.replace('_', '-')} or --kubectl"]
    return ["only one of --compose or --kubectl"] if options.compose else []


def outage_flags(options: argparse.Namespace, scenario_id: str) -> list[str]:
    commands = OUTAGE_COMMANDS[scenario_id]
    if not any(getattr(options, name, None) for name in commands):
        return orchestrator_flags(options)
    proven = [] if scenario_id == "redis-outage" else orchestrator_flags(options)
    return [*flags(options, *commands), *proven]


def missing(options: argparse.Namespace, scenario_id: str) -> list[str]:
    absent = flags(options, "report_url") if scenario_id in (*NEEDS_CONTROL, "service-kill") else []
    if scenario_id in ORCHESTRATED:
        absent += orchestrator_flags(options)
    if scenario_id in OUTAGE_COMMANDS:
        absent += outage_flags(options, scenario_id)
    if scenario_id in ("hpa-scale-out", "node-drain"):
        absent += flags(options, "kubectl")
    for name, flag in (("zero-downtime-deploy", "deploy_command"), ("migration-rerun", "migrate_command"),
                       ("disk-space", "disk_command")):
        if scenario_id == name:
            absent += command_or_cluster(options, flag)
    if scenario_id == "migration-compatibility" and not getattr(options, "next_migrate_command", None):
        if not getattr(options, "kubectl", None):
            absent.append("--next-migrate-command")
        elif not getattr(options, "next_migrate_image", None):
            absent.append("--next-migrate-image or --next-migrate-command")
    if scenario_id == "bad-release-rollback":
        if not flags(options, "bad_release_tag"):
            absent += flags(options, "compose", "release_env_file")
        elif flags(options, "kubectl"):
            absent.append("--bad-release-tag or --kubectl")
    if scenario_id == "last-item-contention" and not (
            options.contention_query or (options.contention_sku and options.contention_stock is not None)
            or getattr(options, "kubectl", None)):
        absent.append("--contention-query or --kubectl")
    if scenario_id == "duplicate-webhook" and not os.environ.get("PAYMENT_WEBHOOK_SECRET"):
        absent.append("PAYMENT_WEBHOOK_SECRET")
    if scenario_id in WORKLOAD_SCENARIOS:
        absent += flags(options, "workload_lab_url")
    if scenario_id == "certificate-expiry" and not certificate_targets(Run(options, scenario_id)):
        absent.append("an https target or --tls-hosts")
    return absent


def capabilities(options: argparse.Namespace) -> list[str]:
    return [scenario_id for scenario_id in SCENARIOS
            if refusal(options.environment, options.url, scenario_id) or not missing(options, scenario_id)]


def claim(options: argparse.Namespace, busy: bool = False) -> dict[str, Any] | None:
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
                execute(options, claimed["scenarioId"], claimed["runId"], claimed.get("params"))
            finally:
                busy.clear()
        time.sleep(heartbeat_seconds)


def from_environment(name: str, default: str | None = None) -> str | None:
    return os.environ.get(f"RELIABILITY_{name.upper().replace('-', '_')}") or default


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__, epilog="Every option also reads RELIABILITY_<NAME>.")
    parser.add_argument("scenarios", nargs="*", metavar="scenario", help=f"all, or any of: {', '.join(SCENARIOS)}")
    parser.add_argument("--watch", action="store_true", help="Wait for runs started from the admin page")

    def option(name: str, default: str | None = None, **extra: Any) -> None:
        parser.add_argument(f"--{name}", default=from_environment(name, default), **extra)

    option("environment", "local", choices=ENVIRONMENTS, help="What the target is; decides which scenarios may run")
    option("url", help="API gateway of the stack under test")
    option("report-url", help="Backoffice API base ending in /api/v1; needs INTERNAL_SERVICE_TOKEN")
    option("commit")
    option("rps", "20", type=int)
    option("soak-minutes", "10", type=int)
    option("sku", help="SKU to buy; read from the catalogue when unset")
    option("contention-sku")
    option("contention-stock", type=int)
    option("contention-query", help="Command printing '<sku> <available>' for a fresh contention target")
    for name in ("deploy-command", "database-stop", "database-start", "redis-stop", "redis-start", "broker-stop", "broker-start"):
        option(name)
    option("kill-command", help="Accepted from older launch scripts and not used: service-kill always sends SIGKILL")
    option("compose", help="docker compose command prefix for the stack under test")
    option("migrate-command", help="Command that re-applies every database migration")
    option("disk-command", help="Command printing 'df -Pk' output for the hosts of the stack")
    option("tls-hosts", help="Extra host[:port] certificates to check, comma separated")
    option("kubectl", help="kubectl command prefix including --context")
    option("bad-release-tag", help="Published image tag that never becomes healthy, for the Compose rollback drill")
    option("release-env-file", help="Env file passed to deploy.sh and rollback.sh")
    option("next-migrate-command", help="Command applying only the next release's migrations")
    option("next-migrate-image", help="db-migrate image of the next release, run as a Kubernetes Job")
    option("workload-lab-url", help="Internal URL of the isolated workload-lab API service")
    option("workload-lab-worker-url", help="Optional internal URL of the workload-lab worker stats endpoint")
    options = parser.parse_args(argv)
    unknown = [name for name in options.scenarios if name not in (*SCENARIOS, "all")]
    if unknown:
        parser.error(f"unknown scenario: {', '.join(unknown)}")
    if not options.url:
        parser.error("name the target with --url or RELIABILITY_URL")
    if options.environment not in ENVIRONMENTS:
        parser.error(f"environment must be one of {', '.join(ENVIRONMENTS)}")
    return options


def execute(options: argparse.Namespace, scenario_id: str, run_id: str | None = None,
            params: dict[str, Any] | None = None) -> tuple[str, str]:
    run = Run(options, scenario_id, run_id, params)
    reason = refusal(options.environment, options.url, scenario_id)
    if not reason and missing(options, scenario_id):
        reason = f"not configured: needs {' and '.join(missing(options, scenario_id))}"
    if reason:
        run.report("SKIPPED", 100, note=reason)
        return "SKIPPED", reason
    run.report("RUNNING", 0)
    try:
        metrics, checks = SCENARIOS[scenario_id](run)
    except Unsupported as error:
        run.report("SKIPPED", 100, note=str(error))
        return "SKIPPED", str(error)
    except (RuntimeError, OSError, KeyError, ValueError, StopIteration, subprocess.SubprocessError) as error:
        note = f"{error} {getattr(error, 'stderr', '') or ''}".strip() or type(error).__name__
        run.report("ERROR", 100, note=note)
        return "ERROR", note
    failed = [item["name"] for item in checks if not item["passed"]]
    status = "FAILED" if failed or not checks else "PASSED"
    run.report(status, 100, metrics, checks)
    return status, ", ".join(failed)


def summarize(results: list[tuple[str, str, str]]) -> int:
    print("\nSummary")
    for scenario_id, status, note in results:
        print(f"{status:<8} {scenario_id}{f'  {note}' if note else ''}")
    counts = {status: sum(1 for _, found, _ in results if found == status) for status in STATUSES}
    print(", ".join(f"{count} {status}" for status, count in counts.items()))
    return 1 if counts["FAILED"] or counts["ERROR"] else 0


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
    return summarize([(scenario_id, *execute(options, scenario_id)) for scenario_id in chosen])


if __name__ == "__main__":
    sys.exit(main())
