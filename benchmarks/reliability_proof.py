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


def state(run: Run, service: str) -> dict[str, Any]:
    container = compose(run, "ps", "-a", "-q", service).strip()
    if not container:
        raise FaultNotProven(f"{service} has no container, so no fault can be proven on it")
    command = [*docker_command(run), "inspect", "-f", "{{json .State}}", container]
    return json.loads(subprocess.run(command, check=True, capture_output=True, text=True).stdout)


def require_stopped(run: Run, service: str) -> None:
    if state(run, service).get("Running"):
        raise FaultNotProven(f"{service} is still running, so the outage never happened")
