import argparse
import ssl
import subprocess
import unittest
from unittest import mock

import reliability_proof as proof
import reliability_resilience as resilience
from reliability_core import FaultNotProven, Run, Traffic

DOWN = (503, {"code": "DEPENDENCY_UNAVAILABLE"}, 1.0)


def options(**overrides):
    values = {"url": "https://shop.example.com", "rps": 10, "sku": "SKU-1", "report_url": "r", "commit": None,
              "compose": "docker compose", "environment": "production", "disk_command": "df -Pk /data", "tls_hosts": None}
    return argparse.Namespace(**{**values, **overrides})


def healthy(*_args, **_kwargs):
    return Traffic(latencies=[1.0], failures=0, total=1, seconds=1.0)


def verdicts(result):
    return {item["name"]: item["passed"] for item in result[1]}


class Patched(unittest.TestCase):
    def patch(self, name, module=resilience, **kwargs):
        patcher = mock.patch.object(module, name, **kwargs)
        self.addCleanup(patcher.stop)
        return patcher.start()

    def run_for(self, scenario_id, **overrides):
        return Run(options(**overrides), scenario_id)


class HungUpstream(Patched):
    def scenario(self, answer, paused=True):
        self.compose = self.patch("compose", module=proof, return_value="")
        self.patch("state", module=proof, return_value={"Paused": paused})
        self.patch("wait_healthy", return_value=1.0)
        self.patch("read_traffic", side_effect=healthy)
        hung = [False]
        self.compose.side_effect = lambda _run, action, _service: hung.__setitem__(0, action == "pause") or ""
        self.calls = self.patch("http_call", side_effect=lambda _m, url, *_a, **_k: answer if hung[0] and "products" in url else (200, {}, 1.0))
        return verdicts(resilience.hung_upstream(self.run_for("hung-upstream", environment="local")))

    def test_passes_when_the_gateway_gives_up_in_time(self):
        self.assertTrue(all(self.scenario((504, {}, 30002.0)).values()))
        self.assertEqual("unpause", self.compose.call_args.args[1])

    def test_waits_longer_than_the_gateway_timeout(self):
        self.scenario((504, {}, 30002.0))
        waits = [call.kwargs["timeout"] for call in self.calls.call_args_list if "timeout" in call.kwargs]
        self.assertTrue(waits and all(wait > 30 for wait in waits))

    def test_fails_when_the_answer_comes_after_the_configured_timeout(self):
        self.assertFalse(self.scenario((504, {}, 34000.0))["hungRequestsAnswered"])

    def test_fails_when_the_client_has_to_give_up(self):
        self.assertFalse(self.scenario((0, {}, 35000.0))["hungRequestsAnswered"])

    def test_errors_when_the_upstream_was_not_paused(self):
        with self.assertRaises(FaultNotProven):
            self.scenario((504, {}, 1.0), paused=False)
        self.assertEqual("unpause", self.compose.call_args.args[1])


class ConnectionExhaustion(Patched):
    def scenario(self, refused=True, orders=DOWN):
        self.statements = []

        def fake(_run, *arguments):
            command = arguments[-1]
            self.statements.append(command)
            if command.startswith("SELECT rolconnlimit"):
                return "-1\n"
            if command == "SELECT 1" and refused and any("CONNECTION LIMIT 0" in s for s in self.statements):
                raise subprocess.CalledProcessError(2, "psql", stderr="FATAL: too many connections for role")
            return "1\n"

        self.patch("compose", module=proof, side_effect=fake)
        self.patch("sign_up", return_value={"Authorization": "a"})
        self.patch("wait_healthy", return_value=1.0)
        self.patch("read_traffic", side_effect=healthy)
        self.patch("drive", side_effect=healthy)
        self.patch("RECOVERY_LIMIT_SECONDS", new=0.05)
        exhausted = [True]

        def call(*_args, **_kwargs):
            limited = any("CONNECTION LIMIT 0" in s for s in self.statements) and not any("CONNECTION LIMIT -1" in s for s in self.statements)
            return orders if limited else (200, {}, 1.0)

        self.patch("http_call", side_effect=call)
        return verdicts(resilience.connection_exhaustion(self.run_for("connection-exhaustion", environment="local")))

    def test_passes_on_503_and_restores_the_limit(self):
        self.assertTrue(all(self.scenario().values()))
        self.assertTrue(any("CONNECTION LIMIT -1" in s for s in self.statements))

    def test_fails_on_500(self):
        self.assertFalse(self.scenario(orders=(500, {"code": "INTERNAL_ERROR"}, 1.0))["ordersAnswer503"])

    def test_errors_when_the_role_could_still_connect(self):
        with self.assertRaises(FaultNotProven):
            self.scenario(refused=False)
        self.assertTrue(any("CONNECTION LIMIT -1" in s for s in self.statements))


class PoisonMessage(Patched):
    def scenario(self, committed, produced="Produced to partition 0 at offset 12 with timestamp 1.", logged=True):
        def fake(_run, *arguments):
            text = " ".join(arguments)
            if "topic produce" in text:
                return produced
            if "group describe" in text:
                return f"GROUP g\nTOTAL-LAG 0\n\nTOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG\ncommercelab.order.events 0 {committed} {committed} 0\n"
            if arguments[0] == "logs":
                return "ledger | [eventconsumer] PARKED commercelab.order.events offset 12 in ledger-reconciliation-service-pos.dlq after 0 attempt(s): undecodable\n" if logged else ""
            return ""

        self.patch("compose", module=proof, side_effect=fake)
        self.patch("new_buyer", return_value=({}, "q"))
        self.patch("place_order", return_value=(201, {}))
        self.patch("RECOVERY_LIMIT_SECONDS", new=0.05)
        return verdicts(resilience.poison_message(self.run_for("poison-message", environment="local")))

    def test_passes_when_the_group_moves_past_the_poison_and_the_next_event(self):
        self.assertTrue(all(self.scenario(14).values()))

    def test_fails_when_the_consumer_is_stuck(self):
        self.assertFalse(self.scenario(12)["consumerContinues"])

    def test_fails_when_nothing_was_logged(self):
        self.assertFalse(self.scenario(14, logged=False)["poisonLogged"])

    def test_errors_when_nothing_was_produced(self):
        with self.assertRaises(FaultNotProven):
            self.scenario(14, produced="")


class DiskSpace(Patched):
    def scenario(self, rows):
        process = self.patch("subprocess")
        process.run.return_value.stdout = "Filesystem 1024-blocks Used Available Capacity Mounted on\n" + rows
        return verdicts(resilience.disk_space(self.run_for("disk-space")))

    def test_checks_every_filesystem(self):
        checks = self.scenario("/dev/a 100000000 10000000 90000000 10% /\n/dev/b 100000000 90000000 10000000 90% /var/lib/my data\n")
        self.assertEqual({"space:/": True, "space:/var/lib/my data": False}, checks)

    def test_too_few_free_bytes_fails(self):
        self.assertEqual({"space:/": False}, self.scenario("/dev/a 2000000 1000000 1000000 50% /\n"))

    def test_nothing_measured_is_an_error(self):
        with self.assertRaises(FaultNotProven):
            self.scenario("")


class CertificateExpiry(Patched):
    def scenario(self, outcome, **overrides):
        expiry = self.patch("certificate_expiry_seconds", side_effect=[outcome])
        self.patch("time").time.return_value = 0.0
        result = verdicts(resilience.certificate_expiry(self.run_for("certificate-expiry", **overrides)))
        self.assertEqual(mock.call("shop.example.com", 443), expiry.call_args)
        return result

    def test_passes_with_enough_days_left(self):
        self.assertEqual({"certificate:shop.example.com:443": True}, self.scenario(90 * 86400))

    def test_fails_near_expiry_or_when_rejected(self):
        self.assertFalse(all(self.scenario(3 * 86400).values()))
        self.assertFalse(all(self.scenario(ssl.SSLCertVerificationError("certificate has expired")).values()))


class ConfigPreflight(Patched):
    def scenario(self, faults_reply=(401, {"code": "UNAUTHORIZED"}, 1.0), **overrides):
        replies = {"/health": (200, {}, 1.0), "/internal/faults": faults_reply, "/api/v1/admin/orders": (401, {}, 1.0)}
        self.call = self.patch("http_call", side_effect=lambda _m, url, *_a, **_k: next(
            (reply for path, reply in replies.items() if url.endswith(path)), (200, {}, 1.0)))
        with mock.patch.dict("os.environ", {"INTERNAL_SERVICE_TOKEN": "t"}):
            return verdicts(resilience.config_preflight(self.run_for("config-preflight", **overrides)))

    def test_passes_and_only_reads(self):
        self.assertTrue(all(self.scenario().values()))
        self.assertEqual({"GET"}, {c.args[0] for c in self.call.call_args_list})

    def test_fails_on_fault_injection_or_plain_http_in_production(self):
        self.assertFalse(self.scenario((401, {"code": "INTERNAL_AUTH_REQUIRED"}, 1.0))["faultInjectionOff"])
        self.assertFalse(self.scenario(url="http://shop.example.com")["httpsTarget"])


if __name__ == "__main__":
    unittest.main()
