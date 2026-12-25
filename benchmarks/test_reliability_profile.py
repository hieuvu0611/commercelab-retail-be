import argparse
import contextlib
import io
import os
import pathlib
import subprocess
import tempfile
import unittest
from unittest import mock

import reliability
import reliability_core as core
import reliability_local
import reliability_profile as profile

HERE = pathlib.Path(__file__).resolve().parent
SAFE = {"config-preflight", "certificate-expiry", "disk-space", "forged-tokens", "forged-webhook", "oversized-body"}


def parsed(*argv):
    with mock.patch.dict(os.environ, {}, clear=True):
        return reliability.parse_args(list(argv))


class Guard(unittest.TestCase):
    def test_production_allows_only_the_non_writing_checks(self):
        allowed = {name for name in reliability.SCENARIOS if not profile.refusal("production", "https://shop.example.com", name)}
        self.assertEqual(SAFE, allowed)

    def test_production_refuses_an_id_nobody_has_classified(self):
        self.assertIn("refused in production", profile.refusal("production", "https://shop.example.com", "brand-new"))

    def test_local_refuses_a_remote_target(self):
        self.assertIn("loopback", profile.refusal("local", "https://shop.example.com", "spike"))
        for url in ("http://127.0.0.1:8080", "http://localhost:1", "http://[::1]:2", "http://shop.localhost"):
            self.assertIsNone(profile.refusal("local", url, "spike"))

    def test_staging_allows_destructive_scenarios(self):
        self.assertIsNone(profile.refusal("staging", "https://staging.example.com", "database-outage"))

    def test_a_refused_scenario_never_runs_and_is_reported_skipped(self):
        options = parsed("--url", "https://shop.example.com", "--environment", "production")
        scenario = mock.Mock()
        with mock.patch.dict(reliability.SCENARIOS, {"database-outage": scenario}), contextlib.redirect_stdout(io.StringIO()):
            status, note = reliability.execute(options, "database-outage")
        scenario.assert_not_called()
        self.assertEqual("SKIPPED", status)
        self.assertIn("refused in production", note)

    def test_production_still_claims_refused_runs_so_the_reason_reaches_the_admin_page(self):
        options = parsed("--url", "https://shop.example.com", "--environment", "production")
        self.assertIn("database-outage", reliability.capabilities(options))

    def test_the_disposable_stack_runner_refuses_production(self):
        argv = ["x", "redis-full", "--url", "https://shop.example.com", "--compose", "c", "--project", "p", "--environment", "production"]
        scenario = mock.Mock()
        with mock.patch("sys.argv", argv), mock.patch.dict(reliability_local.SCENARIOS, {"redis-full": scenario}), \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(1, reliability_local.main())
        scenario.assert_not_called()


class Statuses(unittest.TestCase):
    def test_skipped_is_sent_as_an_error_with_the_reason_in_the_note(self):
        options = argparse.Namespace(url="u", commit=None, report_url="http://office/api/v1")
        with mock.patch.object(core, "http_call", return_value=(200, {}, 1.0)) as call, \
                mock.patch.dict(os.environ, {"INTERNAL_SERVICE_TOKEN": "t"}), contextlib.redirect_stdout(io.StringIO()) as out:
            core.Run(options, "spike").report("SKIPPED", 100, note="refused")
        payload = call.call_args.args[2]
        self.assertEqual(("ERROR", "SKIPPED: refused"), (payload["status"], payload["note"]))
        self.assertIn('"status": "SKIPPED"', out.getvalue())

    def outcome(self, scenario):
        options = parsed("--url", "http://127.0.0.1:1")
        with mock.patch.dict(reliability.SCENARIOS, {"spike": scenario}), contextlib.redirect_stdout(io.StringIO()):
            return reliability.execute(options, "spike")[0]

    def test_an_unproven_fault_is_an_error(self):
        self.assertEqual("ERROR", self.outcome(mock.Mock(side_effect=core.FaultNotProven("still running"))))

    def test_a_timed_out_or_unparsable_command_is_an_error_not_a_crash(self):
        for failure in (subprocess.TimeoutExpired("x", 1), ValueError("x"), StopIteration()):
            self.assertEqual("ERROR", self.outcome(mock.Mock(side_effect=failure)))

    def test_missing_configuration_is_skipped(self):
        status, note = None, None
        with contextlib.redirect_stdout(io.StringIO()):
            status, note = reliability.execute(parsed("--url", "http://127.0.0.1:1"), "database-outage")
        self.assertEqual("SKIPPED", status)
        self.assertIn("--compose", note)

    def summary(self, *statuses):
        results = [(f"s{i}", status, "why") for i, status in enumerate(statuses)]
        with contextlib.redirect_stdout(io.StringIO()) as out:
            return reliability.summarize(results), out.getvalue()

    def test_summary_fails_on_failed_or_error_only(self):
        self.assertEqual(0, self.summary("PASSED", "SKIPPED")[0])
        self.assertEqual(1, self.summary("PASSED", "FAILED")[0])
        self.assertEqual(1, self.summary("ERROR")[0])
        self.assertIn("1 PASSED, 0 FAILED, 0 ERROR, 1 SKIPPED", self.summary("PASSED", "SKIPPED")[1])


class Configuration(unittest.TestCase):
    def test_the_environment_supplies_every_target_setting(self):
        env = {"RELIABILITY_URL": "https://s.example.com", "RELIABILITY_SKU": "SKU-X", "RELIABILITY_ENVIRONMENT": "staging",
               "RELIABILITY_COMPOSE": "docker compose", "RELIABILITY_DISK_COMMAND": "df -Pk /"}
        with mock.patch.dict(os.environ, env, clear=True):
            options = reliability.parse_args(["spike"])
        self.assertEqual(("https://s.example.com", "SKU-X", "staging", "docker compose", "df -Pk /"),
                         (options.url, options.sku, options.environment, options.compose, options.disk_command))

    def test_no_target_is_assumed(self):
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()):
            parsed("spike")

    def test_every_flag_of_the_local_lab_script_still_parses(self):
        flags = ["--watch", "--url", "http://127.0.0.1:1", "--report-url", "r", "--commit", "c", "--rps", "10", "--soak-minutes", "3",
                 "--contention-query", "q", "--kill-command", "k", "--database-stop", "a", "--database-start", "b",
                 "--redis-stop", "a", "--redis-start", "b", "--broker-stop", "a", "--broker-start", "b", "--compose", "c",
                 "--migrate-command", "m"]
        self.assertEqual("local", parsed(*flags).environment)

    def test_service_names_can_be_overridden(self):
        with mock.patch.dict(os.environ, {"RELIABILITY_SERVICE_CATALOG": "shop-catalog"}):
            self.assertEqual("shop-catalog", profile.service("catalog"))
        self.assertEqual("catalog-pricing-service", profile.service("catalog"))

    def discovered(self, *skus):
        replies = [(200, {"data": [{"slug": "bag"}]}, 1.0), (200, {"data": {"skus": list(skus)}}, 1.0)]
        run = core.Run(argparse.Namespace(url="u", sku=None), "spike")
        with mock.patch.object(core, "http_call", side_effect=replies):
            return core.target_sku(run)

    def sku(self, name, availability, price=5):
        return {"skuId": name, "unitPriceVnd": price, "availability": availability}

    def test_an_unset_sku_is_read_from_the_catalogue_and_must_be_orderable_and_in_stock(self):
        self.assertEqual("D", self.discovered(
            self.sku("A", "IN_STOCK", None), self.sku("B", "OUT"), self.sku("C", "LOW"), self.sku("D", "IN_STOCK")))
        self.assertEqual("C", self.discovered(self.sku("B", "OUT"), self.sku("C", "LOW")))
        with self.assertRaises(RuntimeError):
            self.discovered(self.sku("B", "OUT"), self.sku("E", "unknown"))


class EntryScript(unittest.TestCase):
    def run_script(self, *args, config=None):
        with tempfile.TemporaryDirectory() as folder:
            stub = pathlib.Path(folder) / "python3"
            stub.write_text('#!/bin/sh\necho "ARGS $*"\necho "URL $RELIABILITY_URL"\n')
            stub.chmod(0o755)
            env = {"PATH": f"{folder}:/usr/bin:/bin"}
            if config is not None:
                path = pathlib.Path(folder) / "config"
                path.write_text(config)
                env["RELIABILITY_CONFIG"] = str(path)
            return subprocess.run(["bash", str(HERE / "run-scenarios.sh"), *args], env=env, capture_output=True, text=True)

    def test_loads_the_config_and_runs_the_named_ids(self):
        result = self.run_script("staging", "spike", "soak", config="RELIABILITY_URL=https://s.example.com\n")
        self.assertIn("--environment staging spike soak", result.stdout)
        self.assertIn("URL https://s.example.com", result.stdout)

    def test_runs_all_when_no_id_is_named(self):
        self.assertIn("--environment local all", self.run_script("local", config="").stdout)

    def test_rejects_an_unknown_environment_and_a_missing_config_file(self):
        self.assertEqual(2, self.run_script("prod", config="").returncode)
        self.assertEqual(2, self.run_script().returncode)


if __name__ == "__main__":
    unittest.main()
