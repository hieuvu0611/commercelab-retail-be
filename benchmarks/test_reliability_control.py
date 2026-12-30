import argparse
import unittest
from unittest import mock

import reliability
import reliability_faults as faults
from reliability_core import USER_AGENT, FaultNotProven, Run, Traffic, http_call

MB = 1 << 20
KEY = ("payment-service", "10.0.0.1")


def options(**overrides):
    values = {"url": "http://gateway", "rps": 10, "report_url": "http://backoffice/api/v1", "commit": None,
              "compose": None, "environment": "staging"}
    return argparse.Namespace(**{**values, **overrides})


def state(started="a", cpu=0.0, resident=20 * MB, limit=256 * MB, cores=0.05):
    return {"startedAt": started, "cpuSeconds": cpu, "residentBytes": resident, "memoryLimitBytes": limit,
            "cpuLimitCores": cores}


def verdicts(result):
    return {item["name"]: item["passed"] for item in result[1]}


class Pressure(unittest.TestCase):
    def scenario(self, scenario, before, sample, **params):
        for name, replacement in {
            "snapshot": mock.Mock(return_value={KEY: before}),
            "inject": mock.Mock(),
            "clear_faults": mock.Mock(),
            "read_traffic": mock.Mock(return_value=Traffic(latencies=[1.0], total=1, seconds=1.0)),
            "read_traffic_with_sample": mock.Mock(
                return_value=(Traffic(latencies=[1.0], total=1, seconds=1.0), {KEY: sample}, 10.0)),
        }.items():
            patcher = mock.patch.object(faults, name, replacement)
            setattr(self, name, patcher.start())
            self.addCleanup(patcher.stop)
        run = Run(options(), "scenario", params={"services": [KEY[0]], **params})
        return scenario(run)

    def test_cpu_burns_the_chosen_instance_with_the_chosen_workers(self):
        self.scenario(faults.cpu_saturation, state(), state(cpu=0.5), cpuWorkers=6, durationSeconds=30)
        self.assertEqual((KEY[0], "cpu", 6, 30, KEY[1]), self.inject.call_args.args[1:])
        self.clear_faults.assert_called_once()

    def test_cpu_is_proven_only_when_the_instance_reached_its_limit(self):
        self.assertTrue(verdicts(self.scenario(faults.cpu_saturation, state(), state(cpu=0.5)))["targetsStressed"])
        self.assertFalse(verdicts(self.scenario(faults.cpu_saturation, state(), state(cpu=0.1)))["targetsStressed"])

    def test_memory_is_sized_from_the_limit_of_the_instance(self):
        self.scenario(faults.memory_pressure, state(), state(resident=205 * MB), memoryPercent=80)
        self.assertEqual(185, self.inject.call_args.args[3])

    def test_memory_is_proven_by_the_resident_size(self):
        self.assertTrue(verdicts(self.scenario(faults.memory_pressure, state(), state(resident=205 * MB)))["targetsStressed"])
        self.assertFalse(verdicts(self.scenario(faults.memory_pressure, state(), state(resident=30 * MB)))["targetsStressed"])

    def test_memory_needs_a_limit_to_fill(self):
        with self.assertRaises(FaultNotProven):
            self.scenario(faults.memory_pressure, state(limit=0), state(limit=0))

    def test_a_restart_during_pressure_fails(self):
        self.assertFalse(verdicts(self.scenario(faults.cpu_saturation, state(), state(started="b")))["noRestart"])


class Parameters(unittest.TestCase):
    def test_load_follows_the_parameters_of_the_run(self):
        with mock.patch.object(reliability, "load_profile") as profile:
            reliability.spike(Run(options(), "spike", params={"rps": 40, "durationSeconds": 90}))
        self.assertEqual([(40, 30.0), (400, 30.0), (40, 30.0)], profile.call_args.args[1])

    def test_load_keeps_the_runner_defaults_without_parameters(self):
        with mock.patch.object(reliability, "load_profile") as profile:
            reliability.spike(Run(options(), "spike"))
        self.assertEqual([(10, 15.0), (100, 15.0), (10, 15.0)], profile.call_args.args[1])

    def test_resource_scenarios_need_the_backoffice_not_compose(self):
        self.assertEqual([], reliability.missing(options(), "cpu-saturation"))
        self.assertEqual(["--report-url"], reliability.missing(options(report_url=None), "cpu-saturation"))


class RequestHeaders(unittest.TestCase):
    def sent_user_agent(self, headers=None):
        response = mock.MagicMock(status=200)
        response.__enter__.return_value = response
        response.read.return_value = b"{}"
        with mock.patch("urllib.request.urlopen", return_value=response) as urlopen:
            status, _, _ = http_call("GET", "https://example.com/api/v1/products", headers=headers)
        self.assertEqual(200, status)
        return urlopen.call_args.args[0].get_header("User-agent")

    def test_http_call_sets_a_user_agent_and_allows_override(self):
        self.assertEqual(USER_AGENT, self.sent_user_agent())
        self.assertEqual("CustomAgent/1.0", self.sent_user_agent({"User-Agent": "CustomAgent/1.0"}))


if __name__ == "__main__":
    unittest.main()
