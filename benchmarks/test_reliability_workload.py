import argparse
import unittest
from unittest import mock

import reliability
import reliability_workload as workload
from reliability_core import FaultNotProven, Run, Traffic


def options(**overrides):
    values = {
        "url": "https://api.example.com",
        "rps": 20,
        "report_url": "http://backoffice/api/v1",
        "workload_lab_url": "http://workload-lab-api:8090",
        "workload_lab_worker_url": "http://workload-lab-worker:8090",
        "commit": None,
        "compose": None,
        "kubectl": None,
        "environment": "staging",
    }
    return argparse.Namespace(**{**values, **overrides})


def verdicts(result):
    return {item["name"]: item["passed"] for item in result[1]}


class WorkloadScenarios(unittest.TestCase):
    def test_missing_requires_workload_lab_url(self):
        self.assertEqual([], reliability.missing(options(), "workload-image-burst"))
        self.assertEqual(["--workload-lab-url"], reliability.missing(options(workload_lab_url=None), "workload-image-burst"))
        self.assertEqual(["--workload-lab-url"], reliability.missing(options(workload_lab_url=None), "workload-queue-backpressure"))

    def test_image_burst_passes_when_jobs_finish_and_browsing_stays_fast(self):
        stats_calls = iter([
            (200, {"data": {"completed": 0, "failed": 0, "active": 0, "queued": 0, "rejected": 0}}, 1.0),
            (200, {"data": {"completed": 4, "failed": 0, "active": 0, "queued": 0, "rejected": 0}}, 1.0),
        ])

        def fake_call(method, url, body=None, headers=None, timeout=10):
            if url.endswith("/api/v1/lab/stats"):
                return next(stats_calls)
            return (202, {"data": {"jobId": "job-1", "status": "QUEUED"}}, 2.0)

        healthy = Traffic(latencies=[100.0, 120.0], failures=0, total=2, seconds=2.0)
        with mock.patch.dict("os.environ", {"INTERNAL_SERVICE_TOKEN": "tok"}), \
                mock.patch.object(workload, "http_call", side_effect=fake_call), \
                mock.patch.object(workload, "read_traffic", return_value=healthy), \
                mock.patch.object(workload, "wait_drained", return_value=0):
            result = workload.workload_image_burst(Run(options(), "workload-image-burst", params={"rps": 10, "durationSeconds": 10}))
        self.assertTrue(all(verdicts(result).values()), result)

    def test_image_burst_fails_when_browsing_degrades(self):
        stats_calls = iter([
            (200, {"data": {"completed": 0, "failed": 0, "active": 0, "queued": 0, "rejected": 0}}, 1.0),
            (200, {"data": {"completed": 2, "failed": 0, "active": 0, "queued": 0, "rejected": 0}}, 1.0),
        ])

        def fake_call(method, url, body=None, headers=None, timeout=10):
            if url.endswith("/api/v1/lab/stats"):
                return next(stats_calls)
            return (202, {"data": {"jobId": "job-1", "status": "QUEUED"}}, 2.0)

        degraded = Traffic(latencies=[900.0], failures=1, total=2, seconds=2.0)
        with mock.patch.dict("os.environ", {"INTERNAL_SERVICE_TOKEN": "tok"}), \
                mock.patch.object(workload, "http_call", side_effect=fake_call), \
                mock.patch.object(workload, "read_traffic", return_value=degraded), \
                mock.patch.object(workload, "wait_drained", return_value=0):
            result = workload.workload_image_burst(Run(options(), "workload-image-burst"))
        found = verdicts(result)
        self.assertTrue(found["workloadCompleted"])
        self.assertFalse(found["errorRate"])
        self.assertFalse(found["p95Latency"])

    def test_queue_backpressure_passes_on_503_and_clean_drain(self):
        replies = iter([(202, {}, 1.0)] * 20 + [(503, {"code": "QUEUE_FULL"}, 1.0)] * 12)

        def fake_call(method, url, body=None, headers=None, timeout=10):
            if url.endswith("/api/v1/lab/stats"):
                return (200, {"data": {"queueCapacity": 16, "queued": 0, "active": 0, "completed": 20, "failed": 0, "rejected": 12}}, 1.0)
            return next(replies)

        healthy = Traffic(latencies=[80.0], failures=0, total=2, seconds=2.0)
        with mock.patch.dict("os.environ", {"INTERNAL_SERVICE_TOKEN": "tok"}), \
                mock.patch.object(workload, "http_call", side_effect=fake_call), \
                mock.patch.object(workload, "read_traffic", return_value=healthy), \
                mock.patch.object(workload, "wait_drained", return_value=0):
            result = workload.workload_queue_backpressure(Run(options(), "workload-queue-backpressure"))
        self.assertTrue(all(verdicts(result).values()), result)

    def test_queue_backpressure_raises_not_proven_without_503(self):
        def fake_call(method, url, body=None, headers=None, timeout=10):
            if url.endswith("/api/v1/lab/stats"):
                return (200, {"data": {"queueCapacity": 16, "queued": 0, "active": 0, "completed": 32, "failed": 0, "rejected": 0}}, 1.0)
            return (202, {}, 1.0)

        healthy = Traffic(latencies=[80.0], failures=0, total=2, seconds=2.0)
        with mock.patch.dict("os.environ", {"INTERNAL_SERVICE_TOKEN": "tok"}), \
                mock.patch.object(workload, "http_call", side_effect=fake_call), \
                mock.patch.object(workload, "read_traffic", return_value=healthy), \
                mock.patch.object(workload, "wait_drained", return_value=0):
            with self.assertRaises(FaultNotProven):
                workload.workload_queue_backpressure(Run(options(), "workload-queue-backpressure"))


if __name__ == "__main__":
    unittest.main()
