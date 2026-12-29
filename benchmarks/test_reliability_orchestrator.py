import argparse
import json
import subprocess
import threading
import unittest
import urllib.parse
from unittest import mock

import reliability
import reliability_faults as faults
import reliability_orchestrator as orchestrator
import reliability_outages as outages
import reliability_release as release
import reliability_resilience as resilience
from reliability_core import FaultNotProven, Run, Traffic, Unsupported

KUBECTL = "kubectl --context default"
NAMES = {"catalog-pricing-service": "Deployment", "postgres": "StatefulSet"}


def options(**overrides):
    values = {"url": "https://api.example.com", "rps": 7, "sku": "SKU-1", "report_url": "http://office/api/v1",
              "commit": None, "compose": None, "kubectl": KUBECTL, "environment": "staging", "database_stop": None,
              "database_start": None, "redis_stop": None, "redis_start": None, "broker_stop": None,
              "broker_start": None, "deploy_command": None, "migrate_command": None, "disk_command": None,
              "tls_hosts": None, "contention_query": None, "contention_sku": None, "contention_stock": None,
              "next_migrate_command": None, "next_migrate_image": None, "bad_release_tag": None,
              "release_env_file": None}
    return argparse.Namespace(**{**values, **overrides})


class FakeKubectl:
    def __init__(self, stuck=False, replaced=True, job="Complete"):
        self.calls, self.stdin = [], []
        self.replicas = {name: 2 for name in NAMES}
        self.generation, self.stuck, self.replaced, self.job = 1, stuck, replaced, job

    def __call__(self, arguments, stdin=""):
        words = arguments[3:]
        self.calls.append(words)
        self.stdin.append(stdin)
        return subprocess.CompletedProcess(arguments, 0, self.answer(words), "")

    def answer(self, words):
        if "scale" in words:
            self.replicas[words[words.index("scale") + 1].split("/")[1]] = int(words[-1].split("=")[1])
        elif "restart" in words or "delete" in words:
            self.generation += self.replaced
        elif "get" not in words:
            return "output"
        elif "deployments,statefulsets" in words:
            space = words[1]
            return json.dumps({"items": [
                {"kind": kind, "metadata": {"name": name},
                 "spec": {"replicas": self.replicas[name], "selector": {"matchLabels": {"app": f"{name}-label"}}}}
                for name, kind in NAMES.items() if space == "dev"]})
        elif "pods" in words:
            name = words[words.index("-l") + 1].removeprefix("app=").removesuffix("-label")
            count = self.replicas[name] or int(self.stuck)
            return json.dumps({"items": [
                {"metadata": {"uid": f"{name}-{self.generation}-{index}"},
                 "status": {"containerStatuses": [{"state": {"running": {"startedAt": f"t{self.generation}"}}}]}}
                for index in range(count)]})
        elif "job" in words and words[words.index("job") + 1] == "db-migrate":
            return json.dumps({"spec": {
                "selector": {"matchLabels": {"controller-uid": "u"}}, "backoffLimit": 3,
                "template": {"metadata": {"labels": {"controller-uid": "u", "app": "db-migrate-label"}},
                             "spec": {"containers": [{"name": "db-migrate", "image": "old"}]}}}})
        elif "job" in words:
            return json.dumps({"status": {"conditions": [{"type": self.job, "status": "True"}]}})
        return ""


class Cluster(unittest.TestCase):
    def patch(self, module, name, **kwargs):
        patcher = mock.patch.object(module, name, **kwargs)
        self.addCleanup(patcher.stop)
        return patcher.start()

    def fake(self, **overrides):
        fake = FakeKubectl(**overrides)
        self.patch(orchestrator, "command", side_effect=fake)
        self.patch(orchestrator, "STOP_SECONDS", new=0.02)
        environment = mock.patch.dict("os.environ", {"RELIABILITY_NAMESPACE": "dev"})
        environment.start()
        self.addCleanup(environment.stop)
        return fake

    def run_for(self, scenario_id, **overrides):
        return Run(options(**overrides), scenario_id)

    def target(self):
        return orchestrator.stack(self.run_for("x"))

    def scales(self, fake):
        return [call[-2:] for call in fake.calls if "scale" in call]


class Quoting(unittest.TestCase):
    def test_arguments_are_quoted_when_the_prefix_goes_through_a_remote_shell(self):
        run = Run(options(kubectl="ssh ops@host sudo kubectl --context default"), "x")
        sent = orchestrator.kubectl_arguments(run, "exec", "pod", "--", "psql", "-c", "SELECT 'a b'; $(id)")
        self.assertEqual("""'SELECT '"'"'a b'"'"'; $(id)'""", sent[-1])

    def test_arguments_are_untouched_for_a_local_kubectl(self):
        run = Run(options(), "x")
        self.assertEqual("a b", orchestrator.kubectl_arguments(run, "a b")[-1])


class Stopping(Cluster):
    def test_scales_to_zero_then_back_to_the_original_replicas(self):
        fake = self.fake()
        with orchestrator.stopped(self.target(), "postgres"):
            self.assertEqual(0, fake.replicas["postgres"])
        self.assertEqual([["statefulset/postgres", "--replicas=0"], ["statefulset/postgres", "--replicas=2"]],
                         self.scales(fake))

    def test_restores_the_replicas_when_observing_fails(self):
        fake = self.fake()
        with self.assertRaises(OSError):
            with orchestrator.stopped(self.target(), "catalog-pricing-service"):
                raise OSError("lost")
        self.assertEqual(2, fake.replicas["catalog-pricing-service"])

    def test_pods_that_stay_prove_nothing_and_are_restored(self):
        fake = self.fake(stuck=True)
        with self.assertRaisesRegex(FaultNotProven, "still has pods"):
            with orchestrator.stopped(self.target(), "postgres"):
                self.fail("the outage was never proven")
        self.assertEqual(2, fake.replicas["postgres"])

    def test_a_workload_already_at_zero_is_left_alone(self):
        fake = self.fake()
        fake.replicas["postgres"] = 0
        with self.assertRaisesRegex(FaultNotProven, "already scaled to zero"):
            with orchestrator.stopped(self.target(), "postgres"):
                pass
        self.assertEqual([], self.scales(fake))

    def test_an_unknown_workload_proves_nothing(self):
        self.fake()
        with self.assertRaises(FaultNotProven):
            self.target().prepare_stop("nothing")

    def test_database_outage_needs_no_hand_written_commands(self):
        fake = self.fake()
        down = (503, {"code": "DEPENDENCY_UNAVAILABLE"}, 1.0)
        answers = iter([(200, {}, 1.0), *[down] * 5])
        self.patch(outages, "http_call", side_effect=lambda *_: next(answers))
        self.patch(outages, "wait_healthy", return_value=1.0)
        self.patch(outages, "read_traffic", return_value=Traffic(latencies=[1.0], total=1, seconds=1.0))
        _, checks = outages.database_outage(self.run_for("database-outage"))
        self.assertTrue(all(item["passed"] for item in checks))
        self.assertEqual(2, fake.replicas["postgres"])


class Restarting(Cluster):
    def test_recreate_rolls_out_and_requires_new_pods(self):
        fake = self.fake()
        self.target().recreate("catalog-pricing-service")
        self.assertTrue(any("restart" in call for call in fake.calls))

    def test_the_same_pods_prove_nothing(self):
        self.fake(replaced=False)
        with self.assertRaisesRegex(FaultNotProven, "old pods"):
            self.target().recreate("catalog-pricing-service")

    def test_interrupt_deletes_the_pods_without_waiting(self):
        fake = self.fake()
        self.target().interrupt("catalog-pricing-service")
        self.assertIn(["-n", "dev", "delete", "pods", "-l", "app=catalog-pricing-service-label", "--wait=false"],
                      fake.calls)


class Commands(Cluster):
    def test_sql_runs_inside_the_store(self):
        fake = self.fake()
        resilience.sql(self.run_for("x"), "SELECT 1")
        self.assertEqual(["-n", "dev", "exec", "statefulset/postgres", "--", "psql"], fake.calls[-1][:6])

    def test_a_failed_command_carries_its_stderr(self):
        self.patch(orchestrator, "command",
                   return_value=subprocess.CompletedProcess([], 1, "", "too many connections"))
        with self.assertRaises(subprocess.CalledProcessError) as failure:
            orchestrator.kubectl(self.run_for("x"), "get", "pods")
        self.assertEqual("too many connections", failure.exception.stderr)

    def test_migrations_run_as_a_copy_of_the_job_which_is_deleted(self):
        fake = self.fake()
        self.target().migrate("next")
        job = json.loads(next(text for text in fake.stdin if text))
        self.assertNotIn("selector", job["spec"])
        self.assertEqual({"app": "db-migrate-label"}, job["spec"]["template"]["metadata"]["labels"])
        self.assertEqual("next", job["spec"]["template"]["spec"]["containers"][0]["image"])
        self.assertEqual(["delete", "job", job["metadata"]["name"], "--wait=false"], fake.calls[-1][2:])

    def test_a_failed_migration_job_fails_and_is_deleted(self):
        fake = self.fake(job="Failed")
        with self.assertRaises(subprocess.CalledProcessError):
            self.target().migrate()
        self.assertIn("delete", fake.calls[-1])

    def test_a_pause_is_unsupported_and_reported_as_skipped(self):
        self.fake()
        with self.assertRaises(Unsupported):
            self.target().pause("catalog-pricing-service")
        scenario = mock.Mock(side_effect=Unsupported("unsupported here"))
        with mock.patch.dict(reliability.SCENARIOS, {"hung-upstream": scenario}), \
                mock.patch.object(Run, "report"):
            self.assertEqual(("SKIPPED", "unsupported here"), reliability.execute(options(), "hung-upstream"))


class Settings(unittest.TestCase):
    def test_kubectl_alone_enables_the_orchestrated_scenarios(self):
        for name in ("database-outage", "redis-outage", "broker-outage", "mongo-outage", "zero-downtime-deploy",
                     "migration-rerun", "disk-space", "last-item-contention", "cold-start", "backup-restore"):
            self.assertEqual([], reliability.missing(options(), name), name)

    def test_two_orchestrators_are_refused(self):
        for name in ("database-outage", "zero-downtime-deploy", "cold-start"):
            self.assertIn("only one of --compose or --kubectl",
                          reliability.missing(options(compose="docker compose"), name), name)

    def test_migration_compatibility_needs_the_next_release(self):
        self.assertTrue(reliability.missing(options(), "migration-compatibility"))
        self.assertEqual([], reliability.missing(options(next_migrate_image="img:next"), "migration-compatibility"))


class BackgroundActions(unittest.TestCase):
    def test_an_unexpected_failure_of_the_action_never_passes(self):
        scenarios = {"migration-rerun": faults.migration_rerun, "redeploy-under-pressure": faults.redeploy_under_pressure,
                     "zero-downtime-deploy": reliability.zero_downtime_deploy}
        target = mock.Mock()
        target.migrate.side_effect = target.recreate.side_effect = ValueError("not json")
        for name, scenario in scenarios.items():
            module = reliability if name == "zero-downtime-deploy" else faults
            with mock.patch.object(module, "stack", return_value=target), mock.patch.object(module, "drive"), \
                    mock.patch.object(faults, "inject"), mock.patch("time.sleep"), \
                    self.assertRaisesRegex(ValueError, "not json"):
                scenario(Run(options(), name))


class SameVersion(unittest.TestCase):
    def same(self, after):
        before = {"api-gateway": {"a": ("v1", 0)}}
        return release.same_version(Run(options(), "migration-compatibility"), before, {"api-gateway": after})

    def test_scaling_keeps_the_version(self):
        self.assertTrue(self.same({"a": ("v1", 0), "b": ("v1", 0)}))

    def test_a_restart_or_another_image_does_not(self):
        self.assertFalse(self.same({"a": ("v1", 1)}))
        self.assertFalse(self.same({"a": ("v2", 0)}))


class GracefulShutdown(unittest.TestCase):
    def scenario(self, answered_before_restart):
        release = threading.Event()
        if answered_before_restart:
            release.set()
        target = mock.Mock(restarts_in_background=True)
        target.interrupt.side_effect = lambda _name: release.set()

        def answer(*_args):
            release.wait(5)
            return 200, {}, 1.0

        with mock.patch.object(faults, "stack", return_value=target), mock.patch.object(faults, "inject"), \
                mock.patch.object(faults, "http_call", side_effect=answer), \
                mock.patch.object(faults, "wait_healthy", return_value=1.0):
            return faults.graceful_shutdown(Run(options(), "graceful-shutdown"))

    def test_requests_in_flight_at_the_restart_must_complete(self):
        _, checks = self.scenario(answered_before_restart=False)
        self.assertTrue(all(item["passed"] for item in checks))

    def test_a_restart_after_every_answer_proves_nothing(self):
        with self.assertRaisesRegex(FaultNotProven, "none was in flight"):
            self.scenario(answered_before_restart=True)


class StalledClients(unittest.TestCase):
    def test_an_https_target_is_reached_over_tls_on_its_default_port(self):
        with mock.patch.object(faults.socket, "create_connection") as connect, \
                mock.patch.object(faults.ssl, "create_default_context") as context:
            faults.open_connection(urllib.parse.urlsplit("https://api.example.com"))
        self.assertEqual(("api.example.com", 443), connect.call_args.args[0])
        context.return_value.wrap_socket.assert_called_once_with(connect.return_value, server_hostname="api.example.com")


class RequestedRate(unittest.TestCase):
    def test_the_run_parameter_sets_the_traffic_of_resource_scenarios(self):
        with mock.patch.object(faults, "drive") as drive:
            faults.read_traffic(Run(options(), "cpu-saturation", params={"rps": 150}), 1)
            faults.read_traffic(Run(options(), "cpu-saturation"), 1)
        self.assertEqual([150, 7], [call.args[1] for call in drive.call_args_list])


if __name__ == "__main__":
    unittest.main()
