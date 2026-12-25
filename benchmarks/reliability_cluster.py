from __future__ import annotations

import concurrent.futures
import json
import shlex
import subprocess
import threading
import time
from typing import Any, Callable

from reliability_core import READ_PATH, FaultNotProven, Run, check, drive, traffic_checks
from reliability_faults import Result, healthy_check, read_traffic, recovery_check, wait_healthy
from reliability_profile import service, setting

UNREADY_PATH = "/drill-never-ready"
BAD_ROLLOUT_TIMEOUT = "60s"
ROLLOUT_TIMEOUT = "180s"
DRAIN_TIMEOUT = "180s"
POLL_SECONDS = 5.0
SCALE_TIMEOUT_SECONDS = 240.0
SETTLE_TIMEOUT_SECONDS = 180.0
HPA_TOLERANCE = 0.1
CONTROL_PLANE_LABEL = "node-role.kubernetes.io/control-plane"
DRAINED_ROLES = ("gateway", "catalog", "order")


def command(arguments: list[str]) -> subprocess.CompletedProcess:
    return subprocess.run(arguments, capture_output=True, text=True)


def while_serving(run: Run, action: Callable[[], Any], rps: int | None = None) -> tuple[Any, Any]:
    done = threading.Event()
    with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
        traffic = pool.submit(drive, run.options.url + READ_PATH, rps or run.options.rps, 1, until=done.is_set)
        try:
            result = action()
        finally:
            done.set()
        return result, traffic.result()


def kubectl_arguments(run: Run, *arguments: str) -> list[str]:
    tokens = shlex.split(run.options.kubectl)
    if not any(token == "--context" or token.startswith("--context=") for token in tokens):
        raise RuntimeError("--kubectl must name the cluster with --context, the current context is never used")
    return [*tokens, *arguments]


def kubectl(run: Run, *arguments: str) -> str:
    done = command(kubectl_arguments(run, *arguments))
    if done.returncode:
        raise RuntimeError(f"kubectl {' '.join(arguments)} failed: {done.stderr.strip()}")
    return done.stdout


def namespace() -> str:
    return setting("NAMESPACE", "commercelab-retail")


def get(run: Run, *arguments: str, within: str | None = None) -> dict[str, Any]:
    return json.loads(kubectl(run, "-n", within or namespace(), "get", *arguments, "-o", "json"))


def ready_replicas(run: Run, deployment: str) -> int:
    return get(run, "deployment", deployment)["status"].get("readyReplicas", 0)


def settled(condition: Callable[[], bool], seconds: float) -> float | None:
    started = time.perf_counter()
    while True:
        if condition():
            return round(time.perf_counter() - started, 1)
        if time.perf_counter() - started >= seconds:
            return None
        time.sleep(POLL_SECONDS)


def condition_is(resource: dict[str, Any], kind: str, status: str) -> bool:
    return any(item["type"] == kind and item["status"] == status for item in resource["status"].get("conditions", []))


def probes_drill_path(pod: dict[str, Any]) -> bool:
    return any(container.get("readinessProbe", {}).get("httpGet", {}).get("path") == UNREADY_PATH
               for container in pod["spec"].get("containers", []))


def rollout_status(run: Run, deployment: str, timeout: str) -> subprocess.CompletedProcess:
    return command(kubectl_arguments(run, "-n", namespace(), "rollout", "status", f"deployment/{deployment}",
                                     f"--timeout={timeout}"))


def bad_release_kubernetes(run: Run) -> Result:
    name = service("gateway")
    original = get(run, "deployment", name)
    wanted = original["spec"]["replicas"]
    if not wanted or original["status"].get("readyReplicas", 0) < wanted:
        raise FaultNotProven(f"{name} is not healthy before the drill")
    patch = [{"op": "replace", "path": "/spec/template/spec/containers/0/readinessProbe/httpGet/path",
              "value": UNREADY_PATH}]
    kubectl(run, "-n", namespace(), "patch", "deployment", name, "--type", "json", "-p", json.dumps(patch))
    try:
        rollout, during = while_serving(run, lambda: rollout_status(run, name, BAD_ROLLOUT_TIMEOUT))
        stuck = [pod for pod in get(run, "pods", "-l", f"app={name}")["items"]
                 if probes_drill_path(pod) and pod["status"]["phase"] == "Running" and condition_is(pod, "Ready", "False")]
        if rollout.returncode == 0 or not stuck:
            raise FaultNotProven(f"the unready version of {name} did not stall the rollout")
    finally:
        kubectl(run, "-n", namespace(), "rollout", "undo", f"deployment/{name}")
        undone = rollout_status(run, name, ROLLOUT_TIMEOUT)
    restored = undone.returncode == 0 and get(run, "deployment", name)["spec"]["template"] == original["spec"]["template"]
    recovery = wait_healthy(run)
    after = read_traffic(run, 5)
    return {**during.metrics(), "stuckPods": len(stuck)}, [
        check("previousVersionKeptServing", "0 failed", during.failures, during.total > 0 and during.failures == 0),
        check("rolloutUndoRestoresTemplate", "original pod template rolled out", "restored" if restored else "differs",
              restored),
        recovery_check(recovery),
        healthy_check(after),
    ]


def cpu_utilization(autoscaler: dict[str, Any]) -> int | None:
    for metric in autoscaler["status"].get("currentMetrics") or []:
        resource = metric.get("resource") or {}
        if resource.get("name") == "cpu":
            return resource["current"].get("averageUtilization")
    return None


def hpa_scale_out(run: Run) -> Result:
    name = setting("HPA", f"{service('gateway')}-hpa")
    autoscaler = get(run, "hpa", name)
    target = autoscaler["spec"]["metrics"][0]["resource"]["target"]["averageUtilization"]
    ceiling, deployment = autoscaler["spec"]["maxReplicas"], autoscaler["spec"]["scaleTargetRef"]["name"]
    if cpu_utilization(autoscaler) is None:
        raise FaultNotProven(f"{name} has no CPU metric; is metrics-server installed?")
    before = ready_replicas(run, deployment)
    if before >= ceiling or autoscaler["status"].get("currentReplicas", 0) >= ceiling:
        raise FaultNotProven(f"{name} is already at its maximum of {ceiling} replicas")
    observed = {"peak": 0, "ready": before}

    def scaled() -> bool:
        observed["peak"] = max(observed["peak"], cpu_utilization(get(run, "hpa", name)) or 0)
        observed["ready"] = ready_replicas(run, deployment)
        return observed["ready"] > before

    rps = int(setting("HPA_RPS", str(run.options.rps * 10)))
    _, load = while_serving(run, lambda: settled(scaled, SCALE_TIMEOUT_SECONDS), rps)
    peak, after = observed["peak"], observed["ready"]
    if peak <= target * (1 + HPA_TOLERANCE):
        raise FaultNotProven(f"the load reached {peak}% CPU, within the autoscaler tolerance of the {target}% target; "
                             "raise RELIABILITY_HPA_RPS")
    return {**load.metrics(), "peakCpuPct": peak, "replicasBefore": before, "replicasAfter": after}, [
        check("scaledOut", f"more than {before} ready replicas", after, after > before),
        traffic_checks(load)[0],
    ]


def schedulable_workers(run: Run) -> list[str]:
    nodes = json.loads(kubectl(run, "get", "nodes", "-o", "json"))["items"]
    return [node["metadata"]["name"] for node in nodes
            if CONTROL_PLANE_LABEL not in node["metadata"].get("labels", {})
            and not node["spec"].get("unschedulable") and condition_is(node, "Ready", "True")]


def pods_of(run: Run, deployments: list[str]) -> list[dict[str, Any]]:
    return [pod for pod in get(run, "pods")["items"] if pod["metadata"].get("labels", {}).get("app") in deployments]


def set_minimum(run: Run, autoscaler: str, replicas: int) -> None:
    kubectl(run, "-n", namespace(), "patch", "hpa", autoscaler, "--type", "merge", "-p",
            json.dumps({"spec": {"minReplicas": replicas}}))


def drain_and_observe(run: Run, deployments: list[str], node: str) -> Result:
    evicted = {pod["metadata"]["uid"] for pod in pods_of(run, deployments) if pod["spec"].get("nodeName") == node}
    try:
        drained, during = while_serving(run, lambda: command(kubectl_arguments(
            run, "drain", node, "--ignore-daemonsets", "--delete-emptydir-data", f"--timeout={DRAIN_TIMEOUT}")))

        def replaced() -> bool:
            present = {pod["metadata"]["uid"] for pod in pods_of(run, deployments)}
            return not present & evicted and all(ready_replicas(run, name) >= 2 for name in deployments)

        recovery = settled(replaced, SETTLE_TIMEOUT_SECONDS)
        remaining = evicted & {pod["metadata"]["uid"] for pod in pods_of(run, deployments)}
        if remaining == evicted:
            raise FaultNotProven(f"no pod left {node}: {drained.stderr.strip()}")
    finally:
        kubectl(run, "uncordon", node)
    return {**during.metrics(), "podsEvicted": len(evicted - remaining)}, [
        check("drainCompletes", "exit 0", f"exit {drained.returncode}", drained.returncode == 0),
        check("podsRescheduled", f"2 ready replicas of each within {SETTLE_TIMEOUT_SECONDS:.0f} s",
              "never" if recovery is None else f"{recovery} s", recovery is not None),
        traffic_checks(during)[0],
    ]


def node_drain(run: Run) -> Result:
    deployments = [service(role) for role in DRAINED_ROLES]
    autoscalers = {f"{name}-hpa": get(run, "hpa", f"{name}-hpa")["spec"] for name in deployments}
    if any(spec["maxReplicas"] < 2 for spec in autoscalers.values()):
        raise FaultNotProven("every drained service needs an autoscaler allowing 2 replicas")
    workers = schedulable_workers(run)
    if len(workers) < 2:
        raise FaultNotProven(f"a drain needs 2 schedulable worker nodes, found {len(workers)}")
    stores = get(run, "pods", within=setting("INFRA_NAMESPACE", "commercelab-infra"))["items"]
    protected = {pod["spec"].get("nodeName") for pod in stores}
    try:
        for name in autoscalers:
            set_minimum(run, name, 2)
        if settled(lambda: all(ready_replicas(run, name) >= 2 for name in deployments), SETTLE_TIMEOUT_SECONDS) is None:
            raise FaultNotProven("the services never reached 2 ready replicas before the drain")
        placed = [pod["spec"].get("nodeName") for pod in pods_of(run, deployments)]
        candidates = [node for node in workers if node not in protected and node in placed]
        if not candidates:
            raise FaultNotProven("every worker running these services also holds a data store; nothing is safe to drain")
        return drain_and_observe(run, deployments, max(candidates, key=placed.count))
    finally:
        for name, spec in autoscalers.items():
            set_minimum(run, name, spec["minReplicas"])
