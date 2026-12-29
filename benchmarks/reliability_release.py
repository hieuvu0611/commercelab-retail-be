from __future__ import annotations

import concurrent.futures
import os
import shlex
import time
from pathlib import Path
from typing import Any

import reliability_cluster as cluster
from reliability_core import FaultNotProven, Run, check, new_buyer, place_order, target_sku, traffic_checks
from reliability_faults import Result, healthy_check, read_traffic, recovery_check, wait_healthy
from reliability_orchestrator import Kubernetes, uses_kubernetes
from reliability_profile import setting
from reliability_proof import compose
from reliability_resilience import sql

REPOSITORY = Path(__file__).resolve().parent.parent
OBSERVE_SECONDS = 2.0
APP_SERVICES = ("api-gateway catalog-pricing-service inventory-warehouse-service order-checkout-service payment-service "
                "fulfillment-shipping-service ledger-reconciliation-service iam-auth-service backoffice-support-service "
                "notification-service")
SCHEMA_VERSIONS_SQL = (
    "SELECT string_agg(table_schema || '=' || (xpath('/row/v/text()', query_to_xml(format("
    "'select max(version_id) as v from %I.goose_db_version', table_schema), false, true, '')))[1]::text, ',' "
    "ORDER BY table_schema) FROM information_schema.tables WHERE table_name = 'goose_db_version'"
)


def app_rows(run: Run, template: str) -> dict[str, str]:
    names = setting("APP_SERVICES", APP_SERVICES).split()
    rows = (line.split(" ", 1) for line in compose(run, "ps", "-a", "--format", template).splitlines() if " " in line)
    return {name: rest for name, rest in rows if name in names}


def app_images(run: Run) -> dict[str, str]:
    return app_rows(run, "{{.Service}} {{.Image}}")


def record_path(name: str) -> Path:
    return Path(os.environ.get("DEPLOY_STATE_DIR") or REPOSITORY / ".deploy") / name


def released(name: str) -> dict[str, str]:
    path = record_path(name)
    if not path.is_file():
        return {}
    return dict(line.split("=", 1) for line in path.read_text().splitlines() if "=" in line)


def script(run: Run, name: str, *arguments: str) -> Any:
    return cluster.command(["bash", str(REPOSITORY / "scripts" / name), *arguments,
                            "--env-file", run.options.release_env_file])


def runs_only(run: Run, tag: str) -> bool:
    images = app_images(run)
    return bool(images) and all(image.endswith(f":{tag}") for image in images.values())


def restore_release(run: Run, current: dict[str, str], previous_record: str) -> None:
    tag = current["IMAGE_TAG"]
    if released("current").get("IMAGE_TAG") != tag or not runs_only(run, tag):
        if released("current").get("IMAGE_TAG") != tag and released("previous").get("IMAGE_TAG") == tag:
            done = script(run, "rollback.sh")
        else:
            done = script(run, "deploy.sh", tag)
        if done.returncode:
            raise RuntimeError(f"could not restore release {tag}, restore it by hand now: {done.stderr.strip()[-400:]}")
    record_path("previous").write_text(previous_record)


def observed_deploy(run: Run, tag: str) -> tuple[Any, bool]:
    seen = False
    with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
        pending = pool.submit(script, run, "deploy.sh", tag)
        while True:
            over = pending.done()
            seen = any(image.endswith(f":{tag}") for image in app_images(run).values()) or seen
            if over:
                return pending.result(), seen
            time.sleep(OBSERVE_SECONDS)


def failed_deploy_checks(run: Run, current: dict[str, str], original: dict[str, str]) -> list[dict[str, Any]]:
    bad = run.options.bad_release_tag
    deployed, seen = observed_deploy(run, bad)
    output = f"{deployed.stdout}\n{deployed.stderr}"
    switched = f"==> Switching to {bad}" in output and f"==> Release {bad} is not healthy" in output
    if deployed.returncode == 0 or not switched or not seen:
        raise FaultNotProven(f"{bad} was not switched in and found unhealthy (seen running: {seen}): {output.strip()[-400:]}")
    record = released("current")
    recovery = wait_healthy(run)
    return [
        check("previousImagesRunning", f"every service on {current['IMAGE_TAG']}", app_images(run), app_images(run) == original),
        check("releaseRecordUnchanged", current["IMAGE_TAG"], record.get("IMAGE_TAG"), record == current),
        recovery_check(recovery),
    ]


def rollback_checks(run: Run, current: dict[str, str], previous: dict[str, str], original: dict[str, str]) -> list[dict[str, Any]]:
    back = script(run, "rollback.sh")
    restored_previous = back.returncode == 0 and runs_only(run, previous["IMAGE_TAG"]) and released("current") == previous
    checks = [check("rollbackScriptRestoresPrevious", previous["IMAGE_TAG"], f"exit {back.returncode}", restored_previous)]
    if back.returncode:
        return checks
    forward = script(run, "rollback.sh")
    returned = forward.returncode == 0 and app_images(run) == original and released("current") == current
    return [*checks, check("secondRollbackReturns", current["IMAGE_TAG"], f"exit {forward.returncode}", returned)]


def bad_release_compose(run: Run) -> Result:
    current, previous, bad = released("current"), released("previous"), run.options.bad_release_tag
    if not current.get("IMAGE_TAG") or previous.get("IMAGE_TAG") in (None, current.get("IMAGE_TAG")):
        raise FaultNotProven("the drill needs two different releases recorded by deploy.sh")
    if bad in (current["IMAGE_TAG"], previous["IMAGE_TAG"]):
        raise FaultNotProven(f"{bad} is a recorded good release, not a bad one")
    if not runs_only(run, current["IMAGE_TAG"]):
        raise FaultNotProven(f"--compose does not show the stack running {current['IMAGE_TAG']}: {app_images(run)}")
    original, previous_record = app_images(run), record_path("previous").read_text()
    try:
        checks = failed_deploy_checks(run, current, original)
    finally:
        restore_release(run, current, previous_record)
    try:
        checks += rollback_checks(run, current, previous, original)
    finally:
        restore_release(run, current, previous_record)
    after = read_traffic(run, 5)
    return after.metrics(), [*checks, healthy_check(after)]


def bad_release_rollback(run: Run) -> Result:
    if run.options.bad_release_tag and run.options.kubectl:
        raise RuntimeError("set --bad-release-tag (Compose) or --kubectl (Kubernetes), not both: --url names one of them")
    if run.options.bad_release_tag:
        return bad_release_compose(run)
    if run.options.kubectl:
        return cluster.bad_release_kubernetes(run)
    raise RuntimeError("needs --bad-release-tag (Compose) or --kubectl (Kubernetes)")


def schema_versions(run: Run) -> dict[str, int]:
    pairs = (item.split("=") for item in sql(run, SCHEMA_VERSIONS_SQL).split(",") if item)
    return {schema: int(version) for schema, version in pairs}


def running_apps(run: Run) -> dict[str, Any]:
    if uses_kubernetes(run):
        return Kubernetes(run).app_instances(setting("APP_SERVICES", APP_SERVICES).split())
    return app_rows(run, "{{.Service}} {{.ID}} {{.Image}}")


def migrate_next_release(run: Run) -> str | None:
    if not run.options.next_migrate_command and uses_kubernetes(run):
        Kubernetes(run).migrate(run.options.next_migrate_image)
        return None
    done = cluster.command(shlex.split(run.options.next_migrate_command))
    return done.stderr.strip()[-400:] if done.returncode else None


def same_version(run: Run, before: dict[str, Any], after: dict[str, Any]) -> bool:
    if not uses_kubernetes(run):
        return before == after
    return before.keys() == after.keys() and all(
        {image for image, _ in pods.values()} == {image for image, _ in after[name].values()}
        and all(after[name][uid][1] == restarts for uid, (_, restarts) in pods.items() if uid in after[name])
        for name, pods in before.items())


def migration_compatibility(run: Run) -> Result:
    versions = schema_versions(run)
    containers = running_apps(run)
    if not versions or not containers:
        raise FaultNotProven("no migrated schema or no running application was found")
    failure, during = cluster.while_serving(run, lambda: migrate_next_release(run))
    if failure is not None:
        raise RuntimeError(f"the next release's migrations failed: {failure}")
    advanced = {schema: f"{versions.get(schema, 0)}->{version}" for schema, version in schema_versions(run).items()
                if version > versions.get(schema, 0)}
    if not advanced:
        raise FaultNotProven("no schema version advanced, so no new migration was exercised")
    if not same_version(run, containers, running_apps(run)):
        raise FaultNotProven("the application containers changed, so the previous version was not the one tested")
    code, _ = place_order(run, new_buyer(run, target_sku(run)), f"compat-{run.run_id}")
    after = read_traffic(run, 5)
    return {**during.metrics(), "schemasAdvanced": len(advanced),
            **{f"{schema}.version": span for schema, span in advanced.items()}}, [
        traffic_checks(during)[0],
        check("previousVersionTakesOrders", "201", code, code in (200, 201)),
        healthy_check(after),
    ]


RELEASE_SCENARIOS = {
    "bad-release-rollback": bad_release_rollback,
    "hpa-scale-out": cluster.hpa_scale_out,
    "node-drain": cluster.node_drain,
    "migration-compatibility": migration_compatibility,
}
