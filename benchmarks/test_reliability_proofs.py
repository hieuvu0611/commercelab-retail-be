import argparse
import unittest
from unittest import mock

import reliability_faults as faults
import reliability_outages as outages
import reliability_proof as proof
from reliability_core import FaultNotProven, Run, Traffic

DOWN = (503, {"code": "DEPENDENCY_UNAVAILABLE"}, 1.0)
UP = (200, {"data": [{"name": "City Bag"}], "metadata": {"searchEngine": "opensearch"}}, 1.0)


def options(**overrides):
    values = {
        "url": "http://gateway", "rps": 10, "sku": "SKU-1", "report_url": None, "commit": None, "compose": "docker compose",
        "kill_command": None, "database_stop": "stop-db", "database_start": "start-db", "environment": "local",
    }
    return argparse.Namespace(**{**values, **overrides})


def healthy(*_args, **_kwargs):
    return Traffic(latencies=[1.0], failures=0, total=1, seconds=1.0)


def verdicts(result):
    return {item["name"]: item["passed"] for item in result[1]}


class Patched(unittest.TestCase):
    module = faults

    def patch(self, name, module=None, **kwargs):
        patcher = mock.patch.object(module or self.module, name, **kwargs)
        self.addCleanup(patcher.stop)
        return patcher.start()

    def run_for(self, scenario_id, **overrides):
        return Run(options(**overrides), scenario_id)


class ContainerState(Patched):
    module = proof

    def test_reads_the_state_through_the_same_docker_as_compose(self):
        run = self.run_for("x", compose="docker --context remote compose -f a.yml")
        self.patch("compose", return_value="abc\n")
        inspect = self.patch("subprocess")
        inspect.run.return_value.stdout = '{"Running": false}'
        self.assertEqual({"Running": False}, proof.state(run, "redis"))
        self.assertEqual(["docker", "--context", "remote", "inspect"], inspect.run.call_args.args[0][:4])

    def test_a_service_is_stopped_only_when_every_instance_is(self):
        self.patch("compose", return_value="abc\ndef\n")
        inspect = self.patch("subprocess")
        inspect.run.side_effect = [mock.Mock(stdout='{"Running": false, "Paused": true, "StartedAt": "b"}'),
                                   mock.Mock(stdout='{"Running": true, "Paused": false, "StartedAt": "a"}')]
        self.assertEqual({"Running": True, "Paused": False, "StartedAt": "a"}, proof.state(self.run_for("x"), "catalog"))
        self.assertEqual(["abc", "def"], [c.args[0][-1] for c in inspect.run.call_args_list])

    def test_a_missing_container_proves_nothing(self):
        self.patch("compose", return_value="")
        with self.assertRaises(FaultNotProven):
            proof.state(self.run_for("x"), "redis")

    def test_a_running_container_is_not_stopped(self):
        self.patch("state", return_value={"Running": True})
        with self.assertRaises(FaultNotProven):
            proof.require_stopped(self.run_for("x"), "redis")


class Outage(Patched):
    module = outages

    def setUp(self):
        self.compose = self.patch("compose", return_value="")
        self.shell = self.patch("shell")
        self.stopped = self.patch("require_stopped")
        self.patch("read_traffic", side_effect=healthy)
        self.patch("wait_healthy", return_value=1.0)
        self.patch("RECOVERY_LIMIT_SECONDS", new=0.05)
        self.patch("POLL_SECONDS", new=0.01)

    def answers(self, *replies, then=UP):
        queue = iter(replies)
        return self.patch("http_call", side_effect=lambda *_a, **_k: next(queue, then))


class DatabaseOutage(Outage):
    def test_passes_only_on_503_dependency_unavailable(self):
        self.answers(UP, *[DOWN] * 5)
        self.assertTrue(all(verdicts(outages.database_outage(self.run_for("database-outage"))).values()))

    def test_fails_when_reads_answer_500(self):
        self.answers(UP, *[(500, {"code": "INTERNAL_ERROR"}, 1.0)] * 5)
        self.assertFalse(verdicts(outages.database_outage(self.run_for("database-outage")))["readsAnswer503"])

    def test_errors_and_restores_when_the_database_kept_running(self):
        self.answers(UP)
        self.stopped.side_effect = FaultNotProven("postgres is still running")
        with self.assertRaises(FaultNotProven):
            outages.database_outage(self.run_for("database-outage"))
        self.shell.assert_called_with("start-db")


class MongoOutage(Outage):
    def test_passes_on_503(self):
        self.answers(*[DOWN] * 5)
        self.assertTrue(all(verdicts(outages.mongo_outage(self.run_for("mongo-outage"))).values()))

    def test_status_zero_fails(self):
        self.answers(*[(0, {}, 1.0)] * 5)
        self.assertFalse(verdicts(outages.mongo_outage(self.run_for("mongo-outage")))["readsAnswer503"])

    def test_errors_when_mongo_kept_running(self):
        self.stopped.side_effect = FaultNotProven("running")
        with self.assertRaises(FaultNotProven):
            outages.mongo_outage(self.run_for("mongo-outage"))
        self.assertEqual(mock.call(mock.ANY, "start", "mongodb"), self.compose.call_args)


class SearchOutage(Outage):
    fallback = (200, {"data": [], "metadata": {"searchEngine": "mongodb"}}, 1.0)

    def test_passes_when_search_falls_back_to_mongodb(self):
        self.answers(UP, UP, self.fallback)
        self.assertTrue(all(verdicts(outages.search_outage(self.run_for("search-outage"))).values()))

    def test_errors_without_stopping_when_opensearch_was_not_in_use(self):
        self.answers(UP, self.fallback)
        with self.assertRaises(FaultNotProven):
            outages.search_outage(self.run_for("search-outage"))
        self.compose.assert_not_called()

    def test_fails_when_search_breaks(self):
        self.answers(UP, UP, DOWN)
        self.assertFalse(verdicts(outages.search_outage(self.run_for("search-outage")))["searchFallsBack"])


class CheckoutOutage(Outage):
    def scenario(self, scenario, during, after=(201, {}), reads=None):
        self.buyers = self.patch("new_buyer", return_value=({}, "quote"))
        replies = iter([during])
        self.orders = self.patch("place_order", side_effect=lambda *_: next(replies, after))
        self.patch("http_call", return_value=reads or UP)
        return verdicts(scenario(self.run_for("x")))

    def test_payment_and_inventory_must_refuse_checkout_with_503(self):
        for scenario in (outages.payment_outage, outages.inventory_outage):
            reads = (200, {"data": [{"availability": "unknown"}]}, 1.0)
            self.assertTrue(all(self.scenario(scenario, (503, DOWN[1]), reads=reads).values()))
            self.assertFalse(self.scenario(scenario, (201, {}))["checkoutRefused"])

    def test_recovery_uses_a_new_quote_and_key_each_attempt(self):
        self.scenario(outages.payment_outage, (503, DOWN[1]), after=(503, DOWN[1]))
        keys = [c.args[2] for c in self.orders.call_args_list]
        self.assertEqual(len(keys), len(set(keys)))
        self.assertGreater(len(keys), 2)
        self.assertEqual(len(keys), self.buyers.call_count)

    def test_inventory_outage_keeps_browsing_with_availability_unknown(self):
        def listing(state, status=200):
            return (status, {"data": [{"availability": state}]}, 1.0)

        self.assertTrue(self.scenario(outages.inventory_outage, (503, DOWN[1]), reads=listing("unknown"))["readsReportUnknownStock"])
        for reads in (listing("IN_STOCK"), listing("unknown", 503), (200, {"data": []}, 1.0)):
            self.assertFalse(self.scenario(outages.inventory_outage, (503, DOWN[1]), reads=reads)["readsReportUnknownStock"])


class SlowDependency(Patched):
    def scenario(self, slow_ms, bystander_ms=10.0):
        self.patch("inject")
        self.clear = self.patch("clear_faults")
        self.patch("sign_up", return_value={"Authorization": "a"})
        self.patch("read_traffic", return_value=Traffic(latencies=[slow_ms], total=1, seconds=1.0))
        self.drive = self.patch("drive", return_value=Traffic(latencies=[bystander_ms], total=1, seconds=1.0))
        return faults.slow_dependency(self.run_for("slow-dependency"))

    def test_bystander_is_served_by_another_service(self):
        self.assertTrue(all(verdicts(self.scenario(3100.0)).values()))
        self.assertEqual("http://gateway/api/v1/users/me/addresses", self.drive.call_args.args[0])

    def test_errors_when_the_delay_never_reached_traffic(self):
        with self.assertRaises(FaultNotProven):
            self.scenario(20.0)
        self.clear.assert_called_once()

    def test_fails_when_the_bystander_slows_down(self):
        self.assertFalse(verdicts(self.scenario(3100.0, 900.0))["otherServiceStaysFast"])


class ForgedWebhook(Patched):
    refused = (401, {"code": "INVALID_SIGNATURE"}, 1.0)

    def scenario(self, reply, **overrides):
        self.patch("new_buyer", return_value=({"Authorization": "a"}, "q"))
        self.place = self.patch("place_order", return_value=(201, {"data": {"orderId": "o1", "totalPayableVnd": 5}}))
        self.statuses = iter(["UNPAID", overrides.pop("paid_after", "UNPAID")])
        self.patch("http_call", side_effect=lambda method, *_a, **_k: reply if method == "POST" else (200, {"data": {"paymentStatus": next(self.statuses)}}, 1.0))
        return verdicts(faults.forged_webhook(self.run_for("forged-webhook", **overrides)))

    def test_passes_only_on_401_invalid_signature(self):
        self.assertTrue(all(self.scenario(self.refused).values()))

    def test_any_other_client_error_fails(self):
        for status in (400, 409):
            self.assertFalse(self.scenario((status, {"code": "VALIDATION_FAILED"}, 1.0))["forgeryRejected"])

    def test_refusal_before_reaching_payment_is_an_error(self):
        for reply in ((429, {}, 1.0), (404, {}, 1.0), (0, {}, 1.0), (401, {"code": "UNAUTHORIZED"}, 1.0)):
            with self.assertRaises(FaultNotProven):
                self.scenario(reply)

    def test_fails_when_the_order_became_paid(self):
        self.assertFalse(self.scenario(self.refused, paid_after="PAID")["orderStillUnpaid"])

    def test_production_sends_no_order(self):
        self.assertTrue(all(self.scenario(self.refused, environment="production").values()))
        self.place.assert_not_called()


class ForgedTokens(Patched):
    def scenario(self, status):
        self.call = self.patch("http_call", return_value=(status, {}, 1.0))
        return verdicts(faults.forged_tokens(self.run_for("forged-tokens")))

    def test_passes_only_on_401_and_includes_a_wrongly_signed_jwt(self):
        self.assertTrue(all(self.scenario(401).values()))
        sent = [c.kwargs["headers"]["Authorization"] for c in self.call.call_args_list]
        self.assertTrue(any(value.count(".") == 2 and value.startswith("Bearer eyJ") for value in sent))

    def test_rate_limiting_proves_nothing(self):
        for status in (429, 0, 404):
            with self.assertRaises(FaultNotProven):
                self.scenario(status)

    def test_accepted_or_merely_forbidden_fails(self):
        for status in (200, 403):
            self.assertFalse(self.scenario(status)["allRefused"])


class BackupRestore(Patched):
    def scenario(self, source, restored):
        self.compose = self.patch("compose", return_value=f"noise\nsource={source}\nrestored={restored}\n")
        return faults.backup_restore(self.run_for("backup-restore"))

    def test_compares_counts_taken_from_the_dumped_snapshot(self):
        rows = "iam.users=2,payments.payment_attempts=1"
        self.assertTrue(all(verdicts(self.scenario(rows, rows)).values()))
        script = self.compose.call_args.args[-1]
        self.assertIn("pg_export_snapshot()", script)
        self.assertIn('--snapshot="$SNAPSHOT"', script)
        self.assertNotIn("goose", script)

    def test_fails_on_a_lost_row(self):
        self.assertFalse(verdicts(self.scenario("iam.users=2", "iam.users=1"))["rowCountsMatch"])

    def test_an_empty_database_proves_nothing(self):
        with self.assertRaises(FaultNotProven):
            self.scenario("iam.users=0", "iam.users=0")


class ColdStart(Patched):
    def scenario(self, started, ready=1.0, clock=(100.0, 112.0)):
        self.compose = self.patch("compose", return_value="")
        self.patch("require_stopped")
        self.patch("state", side_effect=[{"StartedAt": value} for value in started])
        self.patch("wait_healthy", return_value=ready)
        self.patch("read_traffic", side_effect=healthy)
        self.patch("time").perf_counter.side_effect = list(clock)
        return faults.cold_start(self.run_for("cold-start"))

    def test_times_from_the_start_command(self):
        metrics, _ = self.scenario(["a", "b"])
        self.assertEqual(12.0, metrics["readySeconds"])
        self.assertEqual(["stop", "start"], [c.args[1] for c in self.compose.call_args_list])

    def test_slow_boot_fails(self):
        self.assertFalse(verdicts(self.scenario(["a", "b"], clock=(100.0, 200.0)))["recovers"])

    def test_errors_when_the_process_never_restarted(self):
        with self.assertRaises(FaultNotProven):
            self.scenario(["a", "a"])


class ServiceKill(Outage):
    def scenario(self, killed, after="b", instances=("one",), **overrides):
        self.patch("containers", return_value=list(instances))
        self.docker = self.patch("docker")
        self.patch("container_state", side_effect=[
            {"StartedAt": "a", "Running": True}, killed, {"StartedAt": after, "Running": True}])
        return outages.service_kill(self.run_for("service-kill", **overrides))

    dead = {"Running": False, "ExitCode": 137, "StartedAt": "a"}

    def test_sends_sigkill_then_starts_the_service_again(self):
        self.assertTrue(all(verdicts(self.scenario(self.dead)).values()))
        self.assertEqual([("kill", "-s", "SIGKILL", "one"), ("start", "one")],
                         [c.args[1:] for c in self.docker.call_args_list])

    def test_only_one_of_several_instances_is_killed_and_the_rest_must_take_over(self):
        checks = verdicts(self.scenario(self.dead, instances=("one", "two")))
        self.assertTrue(checks["otherInstancesTakeOver"])
        self.assertNotIn("two", [argument for c in self.docker.call_args_list for argument in c.args[1:]])

    def test_fails_when_requests_fail_while_another_instance_is_running(self):
        self.patch("read_traffic", return_value=Traffic(latencies=[1.0], failures=1, total=2, seconds=1.0))
        self.assertFalse(verdicts(self.scenario(self.dead, instances=("one", "two")))["otherInstancesTakeOver"])

    def test_a_single_instance_has_nothing_to_take_over(self):
        self.assertNotIn("otherInstancesTakeOver", verdicts(self.scenario(self.dead)))

    def test_an_older_launch_flag_cannot_replace_the_kill(self):
        self.assertTrue(all(verdicts(self.scenario(self.dead, kill_command="restart")).values()))
        self.shell.assert_not_called()
        self.assertEqual("kill", self.docker.call_args_list[0].args[1])

    def test_errors_and_starts_the_service_when_the_kill_did_not_land(self):
        with self.assertRaises(FaultNotProven):
            self.scenario({"Running": True, "ExitCode": 0, "StartedAt": "a"})
        self.assertEqual("start", self.docker.call_args.args[1])

    def test_fails_when_the_process_is_not_new(self):
        self.assertFalse(verdicts(self.scenario(self.dead, after="a"))["processRestarted"])


if __name__ == "__main__":
    unittest.main()
