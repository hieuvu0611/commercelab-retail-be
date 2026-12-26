from __future__ import annotations

import json
import shlex
import subprocess
from typing import Any

from reliability_core import FaultNotProven, Run


def compose(run: Run, *arguments: str) -> str:
    command = [*shlex.split(run.options.compose), *arguments]
    return subprocess.run(command, check=True, capture_output=True, text=True).stdout


def docker_command(run: Run) -> list[str]:
    tokens = shlex.split(run.options.compose)
    return tokens[:tokens.index("compose")] if "compose" in tokens else ["docker"]


def docker(run: Run, *arguments: str) -> str:
    return subprocess.run([*docker_command(run), *arguments], check=True, capture_output=True, text=True).stdout


def containers(run: Run, service: str) -> list[str]:
    found = compose(run, "ps", "-a", "-q", service).split()
    if not found:
        raise FaultNotProven(f"{service} has no container, so no fault can be proven on it")
    return found


def container_state(run: Run, container: str) -> dict[str, Any]:
    return json.loads(docker(run, "inspect", "-f", "{{json .State}}", container))


def state(run: Run, service: str) -> dict[str, Any]:
    states = [container_state(run, container) for container in containers(run, service)]
    combined = dict(states[0])
    if "Running" in combined:
        combined["Running"] = any(each["Running"] for each in states)
    if "Paused" in combined:
        combined["Paused"] = all(each["Paused"] for each in states)
    if "StartedAt" in combined:
        combined["StartedAt"] = min(each["StartedAt"] for each in states)
    return combined


def require_stopped(run: Run, service: str) -> None:
    if state(run, service).get("Running"):
        raise FaultNotProven(f"{service} is still running, so the outage never happened")
