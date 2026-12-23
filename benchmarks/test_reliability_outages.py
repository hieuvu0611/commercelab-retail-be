import argparse
import subprocess
import unittest
from unittest import mock

import reliability
import reliability_outages as outages
from reliability_core import Run, Traffic


def options(**overrides):
    values = {
        "url": "http://gateway", "rps": 10, "sku": "SKU-1", "report_url": None, "commit": None,
        "kill_command": "kill", "compose": "compose", "redis_stop": "stop-redis", "redis_start": "start-redis",
        "broker_stop": "stop-broker", "broker_start": "start-broker", "database_stop": None, "database_start": None,
        "deploy_command": None, "contention_query": None, "contention_sku": None, "contention_stock": None,
        "migrate_command": None,
    }
    return argparse.Namespace(**{**values, **overrides})


def healthy_traffic(*_args, **_kwargs):
    return Traffic(latencies=[1.0], failures=0, total=1, seconds=1.0)


def verdicts(result):
    return {item["name"]: item["passed"] for item in result[1]}


class Patched(unittest.TestCase):
    def patch(self, name, **kwargs):
        patcher = mock.patch.object(outages, name, **kwargs)
        self.addCleanup(patcher.stop)
        return patcher.start()

    def setUp(self):
        self.shell = self.patch("shell")
        self.patch("read_traffic", side_effect=healthy_traffic)
        self.patch("drive", side_effect=healthy_traffic)
        self.wait_healthy = self.patch("wait_healthy", return_value=1.0)
        self.patch("RECOVERY_LIMIT_SECONDS", new=0.05)
        self.patch("RESTART_LEAD_SECONDS", new=0.0)
        self.patch("POLL_SECONDS", new=0.01)

    def run_for(self, scenario_id, **overrides):
        return Run(options(**overrides), scenario_id)


class ServiceKill(Patched):
    def test_passes_when_the_process_start_time_changes(self):
        self.patch("started_at", side_effect=["first", "second"])
        result = outages.service_kill(self.run_for("service-kill"))
        self.assertTrue(all(verdicts(result).values()))
        self.shell.assert_called_once_with("kill")

    def test_fails_when_the_same_process_keeps_serving(self):
        self.patch("started_at", return_value="first")
        result = outages.service_kill(self.run_for("service-kill"))
        self.assertFalse(verdicts(result)["processRestarted"])

    def test_fails_when_the_service_never_comes_back(self):
        self.patch("started_at", return_value="first")
        self.wait_healthy.return_value = None
        checks = verdicts(outages.service_kill(self.run_for("service-kill")))
        self.assertFalse(checks["processRestarted"])
        self.assertFalse(checks["recovers"])

    def test_needs_compose_to_prove_the_restart(self):
        with self.assertRaisesRegex(RuntimeError, "--compose"):
            outages.service_kill(self.run_for("service-kill", compose=None))

    def test_reports_a_failed_kill_command(self):
        self.patch("started_at", return_value="first")
        self.shell.side_effect = subprocess.CalledProcessError(1, "kill")
        with self.assertRaisesRegex(RuntimeError, "kill command failed"):
            outages.service_kill(self.run_for("service-kill"))


class RedisRequests(Patched):
    def test_registers_and_fills_the_cart_as_the_new_shopper(self):
        call = self.patch("http_call", side_effect=[(201, {"data": {"accessToken": "token"}}, 1.0), (200, {}, 1.0)])
        credentials, auth = outages.register_shopper(self.run_for("redis-outage"))
        self.assertEqual({"Authorization": "Bearer token"}, auth)
        register, put = call.call_args_list
        self.assertEqual(("POST", "http://gateway/api/v1/auth/register"), register.args[:2])
        self.assertEqual(credentials["email"], register.args[2]["email"])
        self.assertEqual(("PUT", "http://gateway/api/v1/carts/me/items/SKU-1", {"quantity": 1}, auth), put.args)

    def test_probes_sign_in_and_cart(self):
        call = self.patch("http_call", side_effect=[(503, {}, 1.0), (200, {}, 1.0)])
        statuses = outages.redis_statuses(self.run_for("redis-outage"), ({"email": "e"}, {"Authorization": "a"}))
        self.assertEqual((503, 200), statuses)
        self.assertEqual(
            [mock.call("POST", "http://gateway/api/v1/auth/login", {"email": "e"}),
             mock.call("GET", "http://gateway/api/v1/carts/me", headers={"Authorization": "a"})],
            call.call_args_list,
        )


class RedisOutage(Patched):
    def scenario(self, during, after=(200, 200)):
        self.patch("register_shopper", return_value=("shopper", {}))
        statuses = iter([(200, 200), during])
        self.patch("redis_statuses", side_effect=lambda *_: next(statuses, after))
        return outages.redis_outage(self.run_for("redis-outage"))

    def test_passes_when_sign_in_and_cart_answer_503_then_recover(self):
        self.assertTrue(all(verdicts(self.scenario((503, 503))).values()))
        self.assertEqual([mock.call("stop-redis"), mock.call("start-redis")], self.shell.call_args_list)

    def test_fails_when_sign_in_still_succeeds_during_the_outage(self):
        self.assertFalse(verdicts(self.scenario((200, 503)))["signInFailsClosed"])

    def test_status_zero_does_not_count_as_unavailable(self):
        checks = verdicts(self.scenario((0, 0)))
        self.assertFalse(checks["signInFailsClosed"])
        self.assertFalse(checks["cartFailsClosed"])

    def test_fails_when_the_flows_never_recover(self):
        self.assertFalse(verdicts(self.scenario((503, 503), after=(503, 503)))["recovers"])

    def test_refuses_to_start_when_the_flows_are_already_broken(self):
        self.patch("register_shopper", return_value=("shopper", {}))
        self.patch("redis_statuses", return_value=(500, 200))
        with self.assertRaises(RuntimeError):
            outages.redis_outage(self.run_for("redis-outage"))
        self.shell.assert_not_called()

    def test_restarts_redis_when_a_probe_raises(self):
        self.patch("register_shopper", return_value=("shopper", {}))
        self.patch("redis_statuses", side_effect=[(200, 200), OSError("boom")])
        with self.assertRaises(OSError):
            outages.redis_outage(self.run_for("redis-outage"))
        self.shell.assert_called_with("start-redis")


class BrokerOutage(Patched):
    def scenario(self, order_backlog, order_status=201):
        self.patch("new_buyer", return_value=({}, "quote"))
        self.patch("place_order", return_value=(order_status, {}))
        readings = iter(order_backlog)

        def pending(_run, service, _port):
            if service != outages.ORDER_SERVICE:
                return 0.0
            value = next(readings, order_backlog[-1])
            if isinstance(value, Exception):
                raise value
            return value

        self.patch("outbox_pending", side_effect=pending)
        return outages.broker_outage(self.run_for("broker-outage"))

    def test_passes_when_the_backlog_grows_and_then_drains(self):
        self.assertTrue(all(verdicts(self.scenario([0.0, 1.0, 0.0])).values()))

    def test_fails_when_the_backlog_never_grows(self):
        self.assertFalse(verdicts(self.scenario([0.0]))["backlogGrows"])

    def test_fails_when_the_backlog_never_drains(self):
        self.assertFalse(verdicts(self.scenario([0.0, 1.0]))["backlogDrains"])

    def test_a_missing_metric_is_not_read_as_drained(self):
        checks = verdicts(self.scenario([0.0, 1.0, RuntimeError("missing")]))
        self.assertFalse(checks["backlogDrains"])

    def test_fails_when_checkout_is_refused(self):
        self.assertFalse(verdicts(self.scenario([0.0, 1.0, 0.0], order_status=503))["checkoutAccepted"])

    def test_restarts_the_broker_when_checkout_raises(self):
        self.patch("new_buyer", return_value=({}, "quote"))
        self.patch("outbox_pending", return_value=0.0)
        self.patch("place_order", side_effect=OSError("boom"))
        with self.assertRaises(OSError):
            outages.broker_outage(self.run_for("broker-outage"))
        self.shell.assert_called_with("start-broker")


class OutboxMetric(Patched):
    def read(self, text):
        self.patch("compose", return_value=text)
        return outages.outbox_pending(self.run_for("broker-outage"), outages.ORDER_SERVICE, 8083)

    def test_reads_the_gauge(self):
        text = '# HELP commercelab_outbox_pending_rows x\ncommercelab_outbox_pending_rows{service="o"} 7\n'
        self.assertEqual(7.0, self.read(text))

    def test_raises_when_the_gauge_is_absent_or_unreadable(self):
        for text in ("up 1\n", 'commercelab_outbox_pending_rows{service="o"} x\n'):
            with self.assertRaises(RuntimeError):
                self.read(text)


class Capabilities(unittest.TestCase):
    def test_restart_and_backlog_proofs_need_compose(self):
        offered = reliability.capabilities(options(compose=None))
        self.assertNotIn("service-kill", offered)
        self.assertNotIn("broker-outage", offered)
        self.assertIn("redis-outage", offered)

    def test_offers_all_three_with_compose(self):
        offered = reliability.capabilities(options())
        self.assertLessEqual({"service-kill", "redis-outage", "broker-outage"}, set(offered))


if __name__ == "__main__":
    unittest.main()
