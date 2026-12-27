#!/usr/bin/env python3
import argparse
import base64
import collections
import hashlib
import hmac
import json
import os
import pathlib
import secrets
import signal
import struct
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

SKU = "SKU-BALO-BLACK-20L"
PAID_ORDER_STATUSES = ("CONFIRMED", "IN_FULFILLMENT")
ADDRESS = {"recipient": "Rehearsal Buyer", "phone": "0901234567", "line1": "12 Nguyen Hue", "ward": "Ben Nghe",
           "district": "District 1", "province": "Ho Chi Minh City", "isDefault": True}


def send(method, url, body=None, headers=None):
    request = urllib.request.Request(url, method=method, data=None if body is None else json.dumps(body).encode(),
                                     headers={"Content-Type": "application/json", **(headers or {})})
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            return response.status, response.read(), response.headers
    except urllib.error.HTTPError as error:
        return error.code, error.read(), error.headers


def call(api, method, path, body=None, token=None, headers=None, expected=(200, 201)):
    authorization = {"Authorization": f"Bearer {token}"} if token else {}
    status, raw, _ = send(method, f"{api}/api/v1{path}", body, {**authorization, **(headers or {})})
    if status not in expected:
        raise SystemExit(f"{method} {path} answered {status}: {raw.decode(errors='replace')[:400]}")
    return json.loads(raw).get("data") or {}


def eventually(description, probe, seconds=90):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = probe()
        if result:
            return result
        time.sleep(2)
    raise SystemExit(f"timed out waiting until {description}")


def totp(secret):
    key = base64.b32decode(secret + "=" * (-len(secret) % 8))
    digest = hmac.new(key, struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
    offset = digest[-1] & 0x0F
    return f"{(struct.unpack('>I', digest[offset:offset + 4])[0] & 0x7FFFFFFF) % 1000000:06d}"


def admin_sign_in(options):
    credentials = {"email": os.environ["REHEARSAL_ADMIN_EMAIL"], "password": os.environ["REHEARSAL_ADMIN_PASSWORD"]}
    challenge = call(options.api, "POST", "/auth/login", credentials)
    if not challenge.get("mfaRequired") or challenge.get("mfaEnrolled"):
        raise SystemExit("a new administrator must be asked to enrol a second factor")
    token = {"challengeToken": challenge["challengeToken"]}
    secret = call(options.api, "POST", "/auth/mfa/enroll", token)["secret"]
    codes = call(options.api, "POST", "/auth/mfa/activate", {**token, "code": totp(secret)})["recoveryCodes"]
    again = call(options.api, "POST", "/auth/login", credentials)
    session = call(options.api, "POST", "/auth/mfa/verify",
                   {"challengeToken": again["challengeToken"], "recoveryCode": codes[0]})
    if "ACCESS_ADMIN" not in session.get("roles", []):
        raise SystemExit(f"the bootstrap administrator has roles {session.get('roles')}")
    descriptor = os.open(options.recovery_codes, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(descriptor, "w") as file:
        json.dump(codes[1:], file)
    print("PASS bootstrap administrator enrolled a second factor and signed in")


def live_snapshot(options, token):
    return call(options.backoffice, "GET", "/backoffice/reliability/live", token=token)


def watch_dashboard(options):
    credentials = {"email": os.environ["REHEARSAL_ADMIN_EMAIL"], "password": os.environ["REHEARSAL_ADMIN_PASSWORD"]}
    codes_file = pathlib.Path(options.recovery_codes)
    code, *left = json.loads(codes_file.read_text())
    challenge = call(options.api, "POST", "/auth/login", credentials)["challengeToken"]
    token = call(options.api, "POST", "/auth/mfa/verify", {"challengeToken": challenge, "recoveryCode": code})["accessToken"]
    codes_file.write_text(json.dumps(left))

    target = f"{options.service} replica"

    def replica_incident():
        return [i for i in live_snapshot(options, token)["incidents"] if i["target"] == target and not i["resolvedAt"]]

    if options.expect == "replica-down":
        eventually(f"the dashboard reports {target}", replica_incident, 30)
        [service] = [s for s in live_snapshot(options, token)["services"] if s["id"] == options.service]
        if service["status"] != "UP" or service["instancesReady"] != service["instancesExpected"] - 1:
            raise SystemExit(f"the service must stay up on its other instance: {service}")
        print(f"PASS the dashboard shows {service['instancesReady']}/{service['instancesExpected']} of {options.service} and keeps it up")
        return

    def steady():
        snapshot = live_snapshot(options, token)
        targets = [*snapshot["services"], *snapshot["dependencies"]]
        return snapshot if all(t["status"] == "UP" for t in targets) and not replica_incident() else None

    def restarts(snapshot):
        return {i["id"] for i in snapshot["incidents"] if i["kind"] == "RESTART"}

    before = eventually("every target is up", steady)
    time.sleep(15)
    after = live_snapshot(options, token)
    if restarts(after) - restarts(before):
        raise SystemExit(f"restarts were reported while nothing restarted: {after['incidents'][:5]}")
    print("PASS the dashboard shows every target up and no restart that did not happen")


def place_order(options):
    api = options.api
    email, password = f"buyer.{uuid.uuid4().hex}@rehearsal.test", secrets.token_urlsafe(24)
    token = call(api, "POST", "/auth/register", {"email": email, "password": password, "fullName": "Rehearsal Buyer"})["accessToken"]
    address = call(api, "POST", "/users/me/addresses", ADDRESS, token)["id"]
    search = f"{api}/api/v1/products?q={urllib.parse.quote('City Backpack')}"
    eventually("search finds the demo catalogue", lambda: b"city-backpack" in send("GET", search)[1])
    print("PASS search finds the demo catalogue")
    call(api, "PUT", f"/carts/me/items/{SKU}", {"quantity": 1}, token)
    quote = call(api, "POST", "/quotes", {"addressId": address}, token)["quoteId"]
    order = call(api, "POST", "/orders", {"quoteId": quote, "paymentMethod": "PREPAID"}, token,
                 {"Idempotency-Key": uuid.uuid4().hex})
    attempt = order["paymentAttemptId"]
    headers = {"Authorization": f"Bearer {token}"}
    eventually("the payment attempt exists",
               lambda: send("GET", f"{api}/api/v1/payments/attempts/{attempt}", headers=headers)[0] == 200)
    call(api, "POST", f"/payments/local/{attempt}/process", {}, token)
    paid = eventually("the order is confirmed and paid", lambda: paid_order(api, order["orderId"], token))
    state = {"email": email, "password": password, "orderId": order["orderId"]}
    pathlib.Path(options.state).write_text(json.dumps(state))
    print(f"PASS order {paid['orderId']} is {paid['status']} with payment {paid['paymentStatus']}")


def paid_order(api, order_id, token):
    order = call(api, "GET", f"/orders/{order_id}", token=token)
    return order if order["status"] in PAID_ORDER_STATUSES and order["paymentStatus"] == "CAPTURED" else None


def sign_in_buyer(options):
    state = json.loads(pathlib.Path(options.state).read_text())
    session = call(options.api, "POST", "/auth/login", {"email": state["email"], "password": state["password"]})
    return state, session["accessToken"]


def check_order(options):
    state, token = sign_in_buyer(options)
    order = call(options.api, "GET", f"/orders/{state['orderId']}", token=token)
    if order["status"] not in PAID_ORDER_STATUSES or order["paymentStatus"] != "CAPTURED":
        raise SystemExit(f"the order placed earlier is {order['status']} with payment {order['paymentStatus']}")
    print(f"PASS order {state['orderId']} is still {order['status']} and paid")


def traffic(options):
    _, token = sign_in_buyer(options)
    targets = [(f"{options.api}/health", None), (f"{options.api}/api/v1/products?limit=1", None),
               (f"{options.api}/api/v1/orders", token)]
    targets += [(f"{url}/health", None) for url in options.health]
    stopped = []
    signal.signal(signal.SIGTERM, lambda *_: stopped.append(True))
    total, failures, versions = 0, collections.Counter(), collections.Counter()
    while not stopped:
        for url, bearer in targets:
            total += 1
            try:
                status, _, headers = send("GET", url, headers={"Authorization": f"Bearer {bearer}"} if bearer else None)
            except (urllib.error.URLError, OSError) as error:
                failures[f"{url}: {error}"] += 1
                continue
            if status != 200:
                failures[f"{url}: HTTP {status}"] += 1
            for entry in headers.get_all("X-Served-By") or []:
                fields = dict(part.strip().split("=", 1) for part in entry.split(";") if "=" in part)
                versions[fields.get("version", "?")] += 1
        time.sleep(0.1)
    report = {"requests": total, "failures": dict(failures), "versions": dict(versions)}
    pathlib.Path(options.report).write_text(json.dumps(report))


def burst(options):
    pages = [f"{options.api}/api/v1/products?limit=20", f"{options.api}/api/v1/products/city-backpack"]
    deadline = time.monotonic() + options.seconds
    answers = [[] for _ in range(options.clients)]

    def shop(mine):
        turn = 0
        while time.monotonic() < deadline:
            started = time.monotonic()
            try:
                outcome = send("GET", pages[turn % len(pages)])[0]
            except (urllib.error.URLError, OSError) as error:
                outcome = str(error)
            mine.append((outcome, time.monotonic() - started))
            turn += 1

    clients = [threading.Thread(target=shop, args=(mine,)) for mine in answers]
    for client in clients:
        client.start()
    for client in clients:
        client.join()
    everything = [answer for mine in answers for answer in mine]
    outcomes = collections.Counter(str(outcome) for outcome, _ in everything)
    waits = sorted(seconds for _, seconds in everything)
    slowest = waits[int(len(waits) * 0.99)]
    print(f"{options.clients} clients, {len(everything) / options.seconds:.0f} requests/s, "
          f"median {waits[len(waits) // 2] * 1000:.0f} ms, p99 {slowest * 1000:.0f} ms, answers {dict(outcomes)}")
    failed = len(everything) - outcomes["200"]
    if failed > options.allowed_failures or slowest > options.p99_seconds:
        raise SystemExit(f"{failed} requests failed and p99 was {slowest:.1f}s")
    print(f"PASS {len(everything)} requests from {options.clients} clients at once, {failed} failed")


def assert_traffic(options):
    report = json.loads(pathlib.Path(options.report).read_text())
    print(json.dumps(report, indent=2))
    problems = []
    if report["requests"] < options.minimum:
        problems.append(f"only {report['requests']} requests ran")
    if sum(report["failures"].values()) > options.allowed_failures:
        problems.append(f"{sum(report['failures'].values())} requests failed")
    problems += [f"version {version} never answered" for version in options.answered if version not in report["versions"]]
    if problems:
        raise SystemExit("; ".join(problems))
    print(f"PASS {report['requests']} requests, {sum(report['failures'].values())} failed, {options.allowed_failures} allowed")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("action", choices=["admin-sign-in", "order", "check-order", "traffic", "assert-traffic", "dashboard", "burst"])
    parser.add_argument("--api")
    parser.add_argument("--state", default="buyer.json")
    parser.add_argument("--report", default="traffic.json")
    parser.add_argument("--health", action="append", default=[])
    parser.add_argument("--minimum", type=int, default=200)
    parser.add_argument("--answered", action="append", default=[])
    parser.add_argument("--allowed-failures", type=int, default=0)
    parser.add_argument("--backoffice")
    parser.add_argument("--recovery-codes", default="recovery-codes.json")
    parser.add_argument("--service", default="catalog-pricing-service")
    parser.add_argument("--expect", choices=["steady", "replica-down"], default="steady")
    parser.add_argument("--clients", type=int, default=100)
    parser.add_argument("--seconds", type=int, default=30)
    parser.add_argument("--p99-seconds", type=float, default=5)
    options = parser.parse_args()
    {"admin-sign-in": admin_sign_in, "order": place_order, "check-order": check_order,
     "traffic": traffic, "assert-traffic": assert_traffic, "burst": burst,
     "dashboard": watch_dashboard}[options.action](options)


if __name__ == "__main__":
    sys.exit(main())
