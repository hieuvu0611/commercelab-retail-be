"""Fault control of the services under test through the backoffice, so it works wherever they run."""

from __future__ import annotations

import os
import urllib.parse
from typing import Any

from reliability_core import Run, http_call

CATALOG = "catalog-pricing-service"


def control(run: Run, method: str, query: str = "", body: dict[str, Any] | None = None) -> dict[str, Any]:
    code, reply, _ = http_call(
        method, f"{run.options.report_url}/backoffice/reliability/faults{query}", body,
        {"X-Internal-Token": os.environ["INTERNAL_SERVICE_TOKEN"]},
    )
    if code not in (200, 201):
        raise RuntimeError(f"fault control answered {code}: {reply.get('message') or reply.get('code')}")
    return reply["data"]


def chosen_services(run: Run) -> list[str]:
    return run.params.get("services") or [CATALOG]


def instances(run: Run, name: str) -> list[dict[str, Any]]:
    return control(run, "GET", f"?{urllib.parse.urlencode({'service': name})}")["instances"]


def inject(run: Run, name: str, kind: str, magnitude: int = 1, seconds: int = 1, instance: str | None = None) -> None:
    command = {"service": name, "kind": kind, "magnitude": magnitude, "durationSeconds": seconds}
    control(run, "POST", body={**command, "instance": instance} if instance else command)


def snapshot(run: Run, names: list[str]) -> dict[tuple[str, str], dict[str, Any]]:
    return {(name, state["instance"]): state for name in names for state in instances(run, name)}


def restarted(before: dict[tuple[str, str], dict[str, Any]], after: dict[tuple[str, str], dict[str, Any]]) -> bool:
    return all(key in after and after[key]["startedAt"] != state["startedAt"] for key, state in before.items())


def kept_running(before: dict[tuple[str, str], dict[str, Any]], after: dict[tuple[str, str], dict[str, Any]]) -> bool:
    return all(key in after and after[key]["startedAt"] == state["startedAt"] for key, state in before.items())
