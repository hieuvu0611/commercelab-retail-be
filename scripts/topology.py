#!/usr/bin/env python3
import argparse
import collections
import json
import subprocess
import sys
import urllib.error
import urllib.request

PORTS = {
    "api-gateway": 8080,
    "catalog-pricing-service": 8081,
    "inventory-warehouse-service": 8082,
    "order-checkout-service": 8083,
    "payment-service": 8084,
    "fulfillment-shipping-service": 8085,
    "ledger-reconciliation-service": 8086,
    "iam-auth-service": 8087,
    "backoffice-support-service": 8088,
    "notification-service": 8089,
}
SERVED_BY = "X-Served-By"
PROBE_PATH = "/api/v1/products?limit=1"
ROW = "{:<30} {:<44} {:<22} {:<14} {:<10} {}"


def docker(*arguments):
    return subprocess.run(["docker", *arguments], capture_output=True, text=True, check=True, timeout=30).stdout


def containers(project):
    names = docker("ps", "-a", "--filter", f"label=com.docker.compose.project={project}", "--format", "{{.ID}}").split()
    return json.loads(docker("inspect", *names)) if names else []


def running_identity(container, port):
    try:
        return json.loads(docker("exec", container, "wget", "-qO-", f"http://127.0.0.1:{port}/instance"))
    except (subprocess.SubprocessError, json.JSONDecodeError):
        return {}


def describe(container):
    service = container["Config"]["Labels"].get("com.docker.compose.service", "")
    state = container["State"]
    name = container["Name"].lstrip("/")
    addresses = [network["IPAddress"] for network in container["NetworkSettings"]["Networks"].values() if network["IPAddress"]]
    identity = running_identity(name, PORTS[service]) if state["Running"] else {}
    return {
        "service": service,
        "container": name,
        "address": f"{addresses[0]}:{PORTS[service]}" if addresses else "-",
        "version": identity.get("version", "unknown"),
        "health": state.get("Health", {}).get("Status", state["Status"]),
        "started": state["StartedAt"][:19],
    }


def report_containers(project, expected):
    rows = sorted((describe(c) for c in containers(project)
                   if c["Config"]["Labels"].get("com.docker.compose.service") in PORTS),
                  key=lambda row: (row["service"], row["container"]))
    print(ROW.format("SERVICE", "CONTAINER", "ADDRESS", "VERSION", "HEALTH", "STARTED (UTC)"))
    for row in rows:
        print(ROW.format(row["service"], row["container"], row["address"], row["version"], row["health"], row["started"]))
    problems = [f"{service} has no container" for service in PORTS if service not in {row["service"] for row in rows}]
    problems += [f"{row['container']} is {row['health']}" for row in rows if row["health"] != "healthy"]
    versions = {row["version"] for row in rows}
    if expected:
        problems += [f"{row['container']} runs {row['version']}, not {expected}" for row in rows if row["version"] != expected]
    elif len(versions) > 1:
        problems.append(f"containers run different versions: {', '.join(sorted(versions))}")
    return problems


def served_by(url):
    try:
        with urllib.request.urlopen(url, timeout=15) as response:
            return response.status, response.headers.get_all(SERVED_BY) or []
    except urllib.error.HTTPError as error:
        return error.code, error.headers.get_all(SERVED_BY) or []
    except (urllib.error.URLError, OSError):
        return 0, []


def report_traffic(base, path, count, expected):
    hits, statuses = collections.Counter(), collections.Counter()
    for _ in range(count):
        status, entries = served_by(base.rstrip("/") + path)
        statuses[status] += 1
        for entry in entries:
            fields = dict(part.strip().split("=", 1) for part in entry.split(";") if "=" in part)
            hits[(fields.get("service", "?"), fields.get("address", "?"), fields.get("version", "?"))] += 1
    print(f"{count} requests to {base.rstrip('/')}{path}; statuses {dict(statuses)}")
    print("{:<30} {:<22} {:<14} {}".format("SERVICE", "ADDRESS", "VERSION", "REQUESTS"))
    for (service, address, version), total in sorted(hits.items()):
        print("{:<30} {:<22} {:<14} {}".format(service, address, version, total))
    problems = [f"{total} request(s) answered {status}" for status, total in statuses.items() if status != 200]
    if not hits:
        problems.append("no response names its instance; set EXPOSE_INSTANCE_HEADERS=true and deploy again")
    versions = {version for _, _, version in hits}
    if expected:
        problems += [f"version {version} answered, not {expected}" for version in sorted(versions - {expected})]
    elif len(versions) > 1:
        problems.append(f"different versions answered: {', '.join(sorted(versions))}")
    return problems


def main(argv=None):
    parser = argparse.ArgumentParser(description="Which instances run, and which of them answer requests")
    parser.add_argument("--project", help="Compose project: list its containers (run on the server)")
    parser.add_argument("--url", help="API base URL: send requests and count who answers (run from anywhere)")
    parser.add_argument("--path", default=PROBE_PATH)
    parser.add_argument("--requests", type=int, default=20)
    parser.add_argument("--expect-version")
    options = parser.parse_args(argv)
    if not options.project and not options.url:
        parser.error("give --project, --url or both")
    problems = []
    if options.project:
        problems += report_containers(options.project, options.expect_version)
    if options.url:
        if options.project:
            print()
        problems += report_traffic(options.url, options.path, options.requests, options.expect_version)
    print()
    for problem in problems:
        print(f"PROBLEM: {problem}")
    print("OK" if not problems else f"{len(problems)} problem(s)")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
