import argparse
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import reliability
import reliability_cluster as cluster
import reliability_local
import reliability_orchestrator as orchestrator
import reliability_release as release
from reliability_core import FaultNotProven, Run, Traffic
from reliability_profile import refusal

DRILLS = ("bad-release-rollback", "hpa-scale-out", "node-drain", "migration-compatibility")
KUBECTL = "kubectl --context kind-lab"


def options(**overrides):
    values = {"url": "http://127.0.0.1:38080", "rps": 5, "sku": "SKU-1", "report_url": None, "commit": None,
              "compose": "docker compose", "environment": "local", "kubectl": KUBECTL, "bad_release_tag": None,
              "release_env_file": None, "next_migrate_command": None}
    return argparse.Namespace(**{**values, **overrides})


def healthy(*_args, **_kwargs):
    return Traffic(latencies=[1.0], failures=0, total=1, seconds=1.0)


def verdicts(result):
    return {item["name"]: item["passed"] for item in result[1]}


def finished(code=0, stdout="", stderr=""):
    return subprocess.CompletedProcess([], code, stdout, stderr)


class Patched(unittest.TestCase):
    def patch(self, module, name, **kwargs):
        patcher = mock.patch.object(module, name, **kwargs)
        self.addCleanup(patcher.stop)
        return patcher.start()

    def quiet_traffic(self, module):
        self.patch(cluster, "drive", side_effect=healthy)
        self.patch(module, "read_traffic", side_effect=healthy)
        self.patch(module, "wait_healthy", return_value=1.0)


class Refusals(Patched):
    def test_every_drill_is_registered_and_refused_in_production(self):
        for drill in DRILLS:
            self.assertIn(drill, reliability.SCENARIOS)
            self.assertIn("refused in production", refusal("production", "https://shop.example.com", drill))

    def test_drills_name_the_settings_they_need(self):
        empty = options(kubectl=None, compose=None)
        for drill in DRILLS:
            self.assertTrue(reliability.missing(empty, drill), drill)

    def test_kubectl_must_name_its_cluster(self):
        with self.assertRaisesRegex(RuntimeError, "--context"):
            cluster.kubectl(Run(options(kubectl="kubectl"), "hpa-scale-out"), "get", "nodes")


class FakeCluster:
    def __init__(self, **overrides):
        self.state = {"stuck": True, "utilization": 40, "scales": True, "rollout": 1, "drain": 0, "evicts": True,
                      "spread": True, "workers": ["worker-a", "worker-b"], **overrides}
        self.calls = []
        self.template = {"metadata": {"labels": {"app": "api-gateway"}}, "spec": {"containers": [
            {"name": "api-gateway", "readinessProbe": {"httpGet": {"path": "/ready", "port": 8080}}}]}}
        self.patched = False
        self.minimum = 1
        self.drained = False
        self.cordoned = False
        self.hpa_reads = 0

    def ran(self, *words):
        return [call for call in self.calls if all(word in call for word in words)]

    def pods(self, app=None):
        if self.patched:
            template = json.loads(json.dumps(self.template))
            template["spec"]["containers"][0]["readinessProbe"]["httpGet"]["path"] = cluster.UNREADY_PATH
            ready = "False" if self.state["stuck"] else "True"
            return [{"metadata": {"uid": "new", "labels": {"app": "api-gateway"}}, "spec": template["spec"],
                     "status": {"phase": "Running", "conditions": [{"type": "Ready", "status": ready}]}}]
        generation = "after" if self.drained and self.state["evicts"] else "before"
        return [{"metadata": {"uid": f"{name}-{generation}-{index}", "labels": {"app": name}},
                 "spec": {"nodeName": "worker-b" if self.state["spread"] and index == 0 and generation == "before" else "worker-a"}}
                for name in ("api-gateway", "catalog-pricing-service", "order-checkout-service") for index in range(2)]

    def __call__(self, arguments):
        self.calls.append(arguments)
        words = arguments[3:]
        if "patch" in words and "deployment" in words:
            self.patched = True
        elif "patch" in words and "hpa" in words:
            self.minimum = json.loads(words[words.index("-p") + 1])["spec"]["minReplicas"]
        elif "undo" in words:
            self.patched = False
        elif "rollout" in words:
            return finished(self.state["rollout"] if self.patched else 0)
        elif "drain" in words:
            self.drained, self.cordoned = True, True
            return finished(self.state["drain"])
        elif "uncordon" in words:
            self.cordoned = False
        elif "get" in words:
            return finished(stdout=json.dumps(self.read(words)))
        return finished()

    def read(self, words):
        if "nodes" in words:
            return {"items": [{"metadata": {"name": name, "labels": {}}, "spec": {},
                               "status": {"conditions": [{"type": "Ready", "status": "True"}]}}
                              for name in self.state["workers"]]}
        if "hpa" in words:
            self.hpa_reads += 1
            name = words[words.index("hpa") + 1]
            current = [] if self.state["utilization"] is None else [{"type": "Resource", "resource": {
                "name": "cpu", "current": {"averageUtilization": self.state["utilization"] if self.hpa_reads > 1 else 10}}}]
            return {"spec": {"minReplicas": self.minimum, "maxReplicas": 2,
                             "scaleTargetRef": {"name": name.removesuffix("-hpa")},
                             "metrics": [{"type": "Resource", "resource": {"name": "cpu",
                                          "target": {"averageUtilization": 70}}}]},
                    "status": {"currentReplicas": 1, "currentMetrics": current}}
        if "deployment" in words:
            grown = self.minimum == 2 or (self.state["scales"] and self.hpa_reads > 1)
            ready = 2 if grown else 1
            name = words[words.index("deployment") + 1]
            return {"spec": {"replicas": 1, "template": self.template, "selector": {"matchLabels": {"app": name}}},
                    "status": {"readyReplicas": ready}}
        if "commercelab-infra" in words:
            return {"items": [{"metadata": {"uid": "db", "labels": {}}, "spec": {"nodeName": "worker-a"}}]}
        return {"items": self.pods()}


class ClusterDrill(Patched):
    def fake(self, **overrides):
        fake = FakeCluster(**overrides)
        self.patch(cluster, "command", side_effect=fake)
        self.patch(orchestrator, "command", side_effect=lambda arguments, stdin="": fake(arguments))
        self.patch(cluster, "POLL_SECONDS", new=0)
        self.patch(cluster, "SCALE_TIMEOUT_SECONDS", new=0.05)
        self.patch(cluster, "SETTLE_TIMEOUT_SECONDS", new=0.05)
        self.quiet_traffic(cluster)
        return fake


class KubernetesBadRelease(ClusterDrill):
    def drill(self):
        return verdicts(release.bad_release_rollback(Run(options(), "bad-release-rollback")))

    def test_passes_when_the_stuck_rollout_is_undone(self):
        fake = self.fake()
        self.assertTrue(all(self.drill().values()))
        self.assertTrue(fake.ran("rollout", "undo"))

    def test_errors_and_undoes_when_the_new_version_became_ready(self):
        fake = self.fake(stuck=False, rollout=0)
        with self.assertRaises(FaultNotProven):
            self.drill()
        self.assertTrue(fake.ran("rollout", "undo"))

    def test_undoes_when_observing_fails_midway(self):
        fake = self.fake()
        self.patch(cluster, "drive", side_effect=OSError("traffic lost"))
        with self.assertRaises(OSError):
            self.drill()
        self.assertTrue(fake.ran("rollout", "undo"))


class HpaScaleOut(ClusterDrill):
    def drill(self):
        return verdicts(cluster.hpa_scale_out(Run(options(), "hpa-scale-out")))

    def test_passes_when_replicas_grow_under_load(self):
        self.fake(utilization=150)
        self.assertEqual({"scaledOut": True, "errorRate": True}, self.drill())

    def test_fails_when_the_target_was_exceeded_without_scaling(self):
        self.fake(utilization=150, scales=False)
        self.assertFalse(self.drill()["scaledOut"])

    def test_errors_when_load_never_exceeded_the_target(self):
        self.fake(utilization=30, scales=False)
        with self.assertRaises(FaultNotProven):
            self.drill()

    def test_errors_when_replicas_grew_without_the_load_exceeding_the_target(self):
        self.fake(utilization=40)
        with self.assertRaises(FaultNotProven):
            self.drill()

    def test_errors_without_metrics(self):
        self.fake(utilization=None)
        with self.assertRaisesRegex(FaultNotProven, "metrics-server"):
            self.drill()


class NodeDrain(ClusterDrill):
    def drill(self):
        return verdicts(cluster.node_drain(Run(options(), "node-drain")))

    def test_drains_the_node_without_data_stores_and_restores_everything(self):
        fake = self.fake()
        self.assertTrue(all(self.drill().values()))
        self.assertTrue(fake.ran("drain", "worker-b"))
        self.assertFalse(fake.cordoned)
        self.assertEqual(1, fake.minimum)

    def test_errors_when_only_the_data_store_node_runs_the_services(self):
        fake = self.fake(spread=False)
        with self.assertRaises(FaultNotProven):
            self.drill()
        self.assertFalse(fake.ran("drain"))
        self.assertEqual(1, fake.minimum)

    def test_errors_and_restores_when_nothing_was_evicted(self):
        fake = self.fake(evicts=False, drain=1)
        with self.assertRaises(FaultNotProven):
            self.drill()
        self.assertFalse(fake.cordoned)
        self.assertEqual(1, fake.minimum)

    def test_errors_with_a_single_worker(self):
        self.fake(workers=["worker-a"])
        with self.assertRaises(FaultNotProven):
            self.drill()


class FakeServer:
    def __init__(self, state_dir, **overrides):
        self.state_dir = Path(state_dir)
        self.behaviour = {"bad": "unready", "rollback": 0, **overrides}
        self.running = "v2"
        self.seen_bad = False
        self.calls = []
        self.record("current", "v2")
        self.record("previous", "v1")

    def record(self, name, tag):
        (self.state_dir / name).write_text(f"IMAGE_TAG={tag}\n")

    def tag(self, name):
        return (self.state_dir / name).read_text().split("=")[1].split("\n")[0]

    def images(self, *_args):
        tag = "v3" if self.seen_bad else self.running
        self.seen_bad = False
        return f"api-gateway reg/api-gateway:{tag}\npostgres postgres:16-alpine\n"

    def __call__(self, arguments):
        script, rest = Path(arguments[1]).name, arguments[2:]
        self.calls.append((script, rest[0]))
        if script == "rollback.sh":
            if self.behaviour["rollback"]:
                return finished(1)
            current, previous = self.tag("current"), self.tag("previous")
            self.running = previous
            self.record("current", previous)
            self.record("previous", current)
            return finished()
        tag = rest[0]
        if tag != "v3":
            self.running = tag
            self.record("current", tag)
            return finished()
        if self.behaviour["bad"] == "backup-fails":
            return finished(1, stderr="ERROR: backup failed")
        self.seen_bad = True
        if self.behaviour["bad"] == "healthy":
            self.record("previous", self.running)
            self.record("current", "v3")
            self.running = "v3"
            return finished(stdout="==> Switching to v3")
        return finished(1, "==> Switching to v3\n",
                        "==> Release v3 is not healthy\nERROR: deployment of v3 failed and v2 is running again")


class ComposeBadRelease(Patched):
    def drill(self, **behaviour):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.server = FakeServer(directory.name, **behaviour)
        environment = mock.patch.dict(os.environ, {"DEPLOY_STATE_DIR": directory.name})
        environment.start()
        self.addCleanup(environment.stop)
        self.patch(cluster, "command", side_effect=self.server)
        self.patch(release, "compose", side_effect=self.server.images)
        self.patch(release, "OBSERVE_SECONDS", new=0)
        self.quiet_traffic(release)
        run = Run(options(kubectl=None, bad_release_tag="v3", release_env_file="env"), "bad-release-rollback")
        return verdicts(release.bad_release_rollback(run))

    def test_passes_and_leaves_the_release_records_as_found(self):
        self.assertTrue(all(self.drill().values()))
        self.assertEqual(("v2", "v1"), (self.server.tag("current"), self.server.tag("previous")))
        self.assertEqual([("deploy.sh", "v3"), ("rollback.sh", "--env-file"), ("rollback.sh", "--env-file")],
                         self.server.calls)

    def test_errors_when_the_deploy_failed_before_switching(self):
        with self.assertRaises(FaultNotProven):
            self.drill(bad="backup-fails")

    def test_errors_and_restores_when_the_bad_version_was_healthy(self):
        with self.assertRaises(FaultNotProven):
            self.drill(bad="healthy")
        self.assertEqual("v2", self.server.running)
        self.assertEqual(("v2", "v1"), (self.server.tag("current"), self.server.tag("previous")))

    def test_fails_when_rollback_script_fails(self):
        self.assertFalse(self.drill(rollback=1)["rollbackScriptRestoresPrevious"])
        self.assertEqual("v2", self.server.running)


class AmbiguousTarget(Patched):
    def test_refuses_to_run_both_bad_release_drills_against_one_url(self):
        command = self.patch(cluster, "command")
        with self.assertRaisesRegex(RuntimeError, "not both"):
            release.bad_release_rollback(Run(options(bad_release_tag="v3"), "bad-release-rollback"))
        command.assert_not_called()


class MigrationCompatibility(Patched):
    def drill(self, versions=("orders=19", "orders=20"), containers=("a", "a"), code=201, migrate=0):
        self.patch(release, "sql", side_effect=list(versions))
        self.patch(release, "compose",
                   side_effect=[f"api-gateway {item} reg/api-gateway:v1\n" for item in containers])
        self.patch(cluster, "command", return_value=finished(migrate))
        self.quiet_traffic(release)
        self.patch(release, "new_buyer", return_value=({}, "quote"))
        self.patch(release, "place_order", return_value=(code, {}))
        run = Run(options(kubectl=None, next_migrate_command="migrate-next"), "migration-compatibility")
        return verdicts(release.migration_compatibility(run))

    def test_passes_when_the_old_version_still_takes_orders(self):
        self.assertTrue(all(self.drill().values()))

    def test_fails_when_checkout_breaks(self):
        self.assertFalse(self.drill(code=500)["previousVersionTakesOrders"])

    def test_errors_when_no_schema_advanced(self):
        with self.assertRaises(FaultNotProven):
            self.drill(versions=("orders=19", "orders=19"))

    def test_errors_when_the_application_was_replaced(self):
        with self.assertRaises(FaultNotProven):
            self.drill(containers=("a", "b"))

    def test_errors_when_the_migration_command_fails(self):
        with self.assertRaises(RuntimeError):
            self.drill(migrate=1)


class LocalRunnerSettings(Patched):
    def test_names_come_from_settings_and_credentials_from_the_container(self):
        environment = mock.patch.dict(os.environ, {"RELIABILITY_SERVICE_MONGODB": "docs-db", "RELIABILITY_SERVICE_REDIS": "cache",
                                                   "RELIABILITY_MONGO_DATABASE": "shop_docs"})
        environment.start()
        self.addCleanup(environment.stop)
        compose = self.patch(reliability_local, "compose", return_value="")
        reliability_local.redis(Run(options(), "cache-stampede"), "PING")
        reliability_local.mongo(Run(options(), "cache-stampede"), "1")
        self.assertIn("cache", compose.call_args_list[0].args)
        sent = compose.call_args_list[1].args
        self.assertIn("docs-db", sent)
        self.assertIn("shop_docs", sent)
        self.assertNotIn("mongo_password", " ".join(map(str, sent)))


if __name__ == "__main__":
    unittest.main()
