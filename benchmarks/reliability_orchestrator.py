"""Stops, restarts and inspects the services of the stack under test, on Docker Compose or Kubernetes."""

from __future__ import annotations

import contextlib
import json
import shlex
import subprocess
import uuid
from pathlib import Path
from typing import Any, Iterator

import reliability_proof as proof
from reliability_core import FaultNotProven, Run, Unsupported, wait_until
from reliability_profile import setting

STOP_SECONDS = 120.0
ROLLOUT_TIMEOUT = "600s"
MIGRATION_SECONDS = 660.0
JOB_CONTROLLER_LABELS = (
    "controller-uid", "job-name", "batch.kubernetes.io/controller-uid", "batch.kubernetes.io/job-name",
)


def command(arguments: list[str], stdin: str = "") -> subprocess.CompletedProcess:
    return subprocess.run(arguments, capture_output=True, text=True, input=stdin)


def kubectl_arguments(run: Run, *arguments: str) -> list[str]:
    tokens = shlex.split(run.options.kubectl)
    if not any(token == "--context" or token.startswith("--context=") for token in tokens):
        raise RuntimeError("--kubectl must name the cluster with --context, the current context is never used")
    remote = Path(tokens[0]).name == "ssh"
    return [*tokens, *(map(shlex.quote, arguments) if remote else arguments)]


def kubectl(run: Run, *arguments: str, stdin: str = "") -> str:
    done = command(kubectl_arguments(run, *arguments), stdin)
    if done.returncode:
        raise subprocess.CalledProcessError(done.returncode, f"kubectl {' '.join(arguments)}", done.stdout, done.stderr)
    return done.stdout


def namespace() -> str:
    return setting("NAMESPACE", "commercelab-retail")


def get(run: Run, *arguments: str, within: str | None = None) -> dict[str, Any]:
    return json.loads(kubectl(run, "-n", within or namespace(), "get", *arguments, "-o", "json"))


def label_selector(workload: dict[str, Any]) -> str:
    return ",".join(f"{key}={value}" for key, value in workload["spec"]["selector"]["matchLabels"].items())


class Compose:
    restarts_in_background = False

    def __init__(self, run: Run) -> None:
        self.run = run

    def prepare_stop(self, name: str) -> None:
        pass

    def stop(self, name: str) -> None:
        proof.compose(self.run, "stop", name)

    def start(self, name: str) -> None:
        proof.compose(self.run, "start", name)

    def require_stopped(self, name: str) -> None:
        proof.require_stopped(self.run, name)

    def prepare_restart(self, name: str) -> None:
        pass

    def interrupt(self, name: str) -> None:
        proof.compose(self.run, "restart", "-t", "20", name)

    def await_replaced(self, name: str) -> None:
        pass

    def recreate(self, name: str) -> None:
        proof.compose(self.run, "up", "-d", "--force-recreate", "--no-deps", "--wait", name)

    def execute(self, name: str, *arguments: str) -> str:
        return proof.compose(self.run, "exec", "-T", name, *arguments)

    def logs(self, name: str, since: str) -> str:
        return proof.compose(self.run, "logs", "--no-color", "--since", since, name)

    def started_at(self, name: str) -> str:
        return proof.state(self.run, name)["StartedAt"]

    def pause(self, name: str) -> None:
        proof.compose(self.run, "pause", name)

    def require_paused(self, name: str) -> None:
        if not proof.state(self.run, name).get("Paused"):
            raise FaultNotProven(f"{name} is not paused")

    def unpause(self, name: str) -> None:
        proof.compose(self.run, "unpause", name)


class Kubernetes:
    restarts_in_background = True

    def __init__(self, run: Run) -> None:
        self.run = run
        self.found: dict[str, tuple[str, dict[str, Any]]] = {}
        self.replicas: dict[str, int] = {}
        self.replaced: dict[str, set[str]] = {}

    def workload(self, name: str) -> tuple[str, dict[str, Any]]:
        if name not in self.found:
            for space in dict.fromkeys((namespace(), setting("INFRA_NAMESPACE", "commercelab-infra"))):
                for item in get(self.run, "deployments,statefulsets", within=space)["items"]:
                    if item["metadata"]["name"] == name:
                        self.found[name] = (space, item)
                        return self.found[name]
            raise FaultNotProven(f"no deployment or statefulset is named {name}, so no fault can be proven on it")
        return self.found[name]

    def target(self, name: str) -> tuple[str, str]:
        space, item = self.workload(name)
        return space, f"{item['kind'].lower()}/{name}"

    def pods(self, name: str) -> list[dict[str, Any]]:
        space, item = self.workload(name)
        return get(self.run, "pods", "-l", label_selector(item), within=space)["items"]

    def live_pods(self, name: str) -> set[str]:
        return {pod["metadata"]["uid"] for pod in self.pods(name) if not pod["metadata"].get("deletionTimestamp")}

    def scale(self, name: str, replicas: int) -> None:
        space, target = self.target(name)
        kubectl(self.run, "-n", space, "scale", target, f"--replicas={replicas}")

    def prepare_stop(self, name: str) -> None:
        self.found.pop(name, None)
        wanted = self.workload(name)[1]["spec"].get("replicas", 0)
        if not wanted:
            raise FaultNotProven(f"{name} is already scaled to zero, so stopping it proves nothing")
        self.replicas[name] = wanted

    def stop(self, name: str) -> None:
        self.scale(name, 0)

    def start(self, name: str) -> None:
        self.scale(name, self.replicas[name])

    def require_stopped(self, name: str) -> None:
        if wait_until(lambda: not self.pods(name), STOP_SECONDS) is None:
            raise FaultNotProven(f"{name} still has pods, so the outage never happened")

    def prepare_restart(self, name: str) -> None:
        self.replaced[name] = self.live_pods(name)
        if not self.replaced[name]:
            raise FaultNotProven(f"{name} has no pod to restart")

    def interrupt(self, name: str) -> None:
        space, item = self.workload(name)
        kubectl(self.run, "-n", space, "delete", "pods", "-l", label_selector(item), "--wait=false")

    def await_replaced(self, name: str) -> None:
        space, target = self.target(name)
        kubectl(self.run, "-n", space, "rollout", "status", target, f"--timeout={ROLLOUT_TIMEOUT}")
        if self.live_pods(name) & self.replaced[name]:
            raise FaultNotProven(f"{name} kept its old pods, so nothing was restarted")

    def recreate(self, name: str) -> None:
        self.prepare_restart(name)
        space, target = self.target(name)
        kubectl(self.run, "-n", space, "rollout", "restart", target)
        self.await_replaced(name)

    def execute(self, name: str, *arguments: str) -> str:
        space, target = self.target(name)
        return kubectl(self.run, "-n", space, "exec", target, "--", *arguments)

    def logs(self, name: str, since: str) -> str:
        space, item = self.workload(name)
        return kubectl(self.run, "-n", space, "logs", "-l", label_selector(item), f"--since={since}", "--tail=-1")

    def started_at(self, name: str) -> str:
        return min((status["state"]["running"]["startedAt"] for pod in self.pods(name)
                    for status in pod["status"].get("containerStatuses", []) if "running" in status["state"]), default="")

    def pause(self, name: str) -> None:
        raise Unsupported("unsupported on Kubernetes: a container cannot be paused, and SIGSTOP sent to PID 1 "
                          "from inside its own PID namespace is ignored")

    def app_instances(self, names: list[str]) -> dict[str, str]:
        found = {}
        for item in get(self.run, "deployments")["items"]:
            name = item["metadata"]["name"]
            if name not in names:
                continue
            found[name] = " ".join(sorted(
                f"{pod['metadata']['uid']}:{status['restartCount']}:{status['image']}"
                for pod in get(self.run, "pods", "-l", label_selector(item))["items"]
                for status in pod["status"].get("containerStatuses", [])))
        return found

    def migrate(self, image: str | None = None) -> None:
        space = namespace()
        source = get(self.run, "job", setting("MIGRATE_JOB", "db-migrate"))["spec"]
        template = source["template"]
        labels = {key: value for key, value in template["metadata"].get("labels", {}).items()
                  if key not in JOB_CONTROLLER_LABELS}
        containers = [{**each, "image": image} if image else each for each in template["spec"]["containers"]]
        name = f"reliability-migrate-{uuid.uuid4().hex[:8]}"
        job = {
            "apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": name, "namespace": space},
            "spec": {
                **{key: value for key, value in source.items() if key not in ("selector", "manualSelector")},
                "template": {"metadata": {"labels": labels}, "spec": {**template["spec"], "containers": containers}},
            },
        }
        kubectl(self.run, "-n", space, "create", "-f", "-", stdin=json.dumps(job))
        try:
            outcome: dict[str, str] = {}

            def finished() -> bool:
                for condition in get(self.run, "job", name)["status"].get("conditions", []):
                    if condition["status"] == "True" and condition["type"] in ("Complete", "Failed"):
                        outcome["type"] = condition["type"]
                return bool(outcome)

            wait_until(finished, MIGRATION_SECONDS)
            if outcome.get("type") != "Complete":
                logs = command(kubectl_arguments(self.run, "-n", space, "logs", f"job/{name}", "--tail=20"))
                raise subprocess.CalledProcessError(
                    1, f"migration job {name}", stderr=f"{outcome.get('type', 'did not finish')}: {logs.stdout}{logs.stderr}")
        finally:
            kubectl(self.run, "-n", space, "delete", "job", name, "--wait=false")


Stack = Compose | Kubernetes


def uses_kubernetes(run: Run) -> bool:
    return bool(getattr(run.options, "kubectl", None))


def stack(run: Run) -> Stack:
    return Kubernetes(run) if uses_kubernetes(run) else Compose(run)


@contextlib.contextmanager
def stopped(target: Stack, name: str) -> Iterator[None]:
    target.prepare_stop(name)
    try:
        target.stop(name)
        target.require_stopped(name)
        yield
    finally:
        target.start(name)
