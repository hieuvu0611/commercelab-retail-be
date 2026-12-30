"""Heavy-task and queue-backpressure scenarios executed against the isolated workload-lab deployment."""

from __future__ import annotations

import concurrent.futures
import os
from typing import Any

from reliability_core import (
    FaultNotProven, Run, check, http_call, in_parallel, traffic_checks, wait_until,
)
from reliability_faults import Result, healthy_check, read_traffic

DEFAULT_IMAGE_JOBS = 8
DEFAULT_OVERLOAD_FACTOR = 16
DRAIN_LIMIT_SECONDS = 60.0
IMAGE_PAYLOAD = {"width": 512, "height": 512, "targetWidth": 128, "targetHeight": 128, "count": 2}
AGGREGATE_PAYLOAD = {"items": 200_000, "mode": "buffered"}


def auth_headers() -> dict[str, str]:
    token = os.environ.get("INTERNAL_SERVICE_TOKEN")
    if not token:
        raise RuntimeError("needs INTERNAL_SERVICE_TOKEN")
    return {"X-Internal-Token": token}


def lab_url(run: Run) -> str:
    return run.options.workload_lab_url.rstrip("/")


def worker_url(run: Run) -> str:
    return (getattr(run.options, "workload_lab_worker_url", None) or run.options.workload_lab_url).rstrip("/")


def read_stats(url: str) -> dict[str, Any]:
    code, body, _ = http_call("GET", f"{url}/api/v1/lab/stats", headers=auth_headers())
    if code != 200:
        raise RuntimeError(f"workload-lab stats answered {code}: {body.get('message') or body.get('code')}")
    return body.get("data") or {}


def wait_drained(url: str, seconds: float = DRAIN_LIMIT_SECONDS) -> int:
    remaining = [-1]

    def drained() -> bool:
        try:
            stats = read_stats(url)
        except RuntimeError:
            return False
        current = int(stats.get("active", 0)) + int(stats.get("queued", 0))
        remaining[0] = current
        return current == 0

    if wait_until(drained, seconds) is None:
        return remaining[0]
    return 0


def workload_image_burst(run: Run) -> Result:
    api = lab_url(run)
    worker = worker_url(run)
    seconds = float(run.params.get("durationSeconds") or 10)
    before = read_stats(worker)
    headers = auth_headers()

    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        browsing_future = pool.submit(read_traffic, run, seconds)
        submit_future = pool.submit(
            in_parallel,
            DEFAULT_IMAGE_JOBS,
            lambda _: http_call("POST", f"{api}/api/v1/lab/image-jobs", IMAGE_PAYLOAD, headers)[:2],
        )
        browsing = browsing_future.result()
        submitted = submit_future.result()

    remaining = wait_drained(worker)
    after_stats = read_stats(worker)
    completed = int(after_stats.get("completed", 0)) - int(before.get("completed", 0))
    lab_500s = sum(1 for status, _ in submitted if status >= 500 and status != 503)
    after = read_traffic(run, 5)
    return {
        **browsing.metrics(),
        "workloadCompleted": completed,
        "workloadRemaining": remaining,
        "labServerErrors": lab_500s,
    }, [
        check("workloadCompleted", "> 0 jobs", completed, completed > 0),
        check("noServerErrors", "0", lab_500s, lab_500s == 0),
        *traffic_checks(browsing),
        healthy_check(after),
    ]


def workload_queue_backpressure(run: Run) -> Result:
    api = lab_url(run)
    worker = worker_url(run)
    seconds = float(run.params.get("durationSeconds") or 10)
    stats = read_stats(api)
    capacity = int(stats.get("queueCapacity") or 16)
    total_jobs = capacity + DEFAULT_OVERLOAD_FACTOR
    headers = auth_headers()

    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        browsing_future = pool.submit(read_traffic, run, seconds)
        submit_future = pool.submit(
            in_parallel,
            total_jobs,
            lambda _: http_call("POST", f"{api}/api/v1/lab/aggregate-jobs", AGGREGATE_PAYLOAD, headers)[:2],
        )
        browsing = browsing_future.result()
        submitted = submit_future.result()

    rejected_503 = sum(1 for status, _ in submitted if status == 503)
    lab_500s = sum(1 for status, _ in submitted if status >= 500 and status != 503)
    remaining = wait_drained(worker)
    if rejected_503 == 0 and lab_500s == 0:
        raise FaultNotProven("overload burst did not trigger 503 backpressure on workload-lab")
    return {
        **browsing.metrics(),
        "submitted": total_jobs,
        "rejected503": rejected_503,
        "labServerErrors": lab_500s,
        "queueRemaining": remaining,
    }, [
        check("backpressureTriggered", "> 0 x 503", rejected_503, rejected_503 > 0),
        check("noServerErrors", "0", lab_500s, lab_500s == 0),
        check("queueDrains", "0 active/queued within 60 s", remaining, remaining == 0),
        *traffic_checks(browsing),
    ]


WORKLOAD_SCENARIOS = {
    "workload-image-burst": workload_image_burst,
    "workload-queue-backpressure": workload_queue_backpressure,
}
