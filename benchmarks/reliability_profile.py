from __future__ import annotations

import ipaddress
import os
import urllib.parse

ENVIRONMENTS = ("local", "staging", "production")

PRODUCTION_SAFE = (
    "config-preflight", "certificate-expiry", "disk-space", "forged-tokens", "forged-webhook", "oversized-body",
)

SERVICES = {
    "catalog": "catalog-pricing-service",
    "order": "order-checkout-service",
    "payment": "payment-service",
    "inventory": "inventory-warehouse-service",
    "ledger": "ledger-reconciliation-service",
    "postgres": "postgres",
    "mongodb": "mongodb",
    "opensearch": "opensearch",
    "redis": "redis",
    "redpanda": "redpanda",
    "gateway": "api-gateway",
    "iam": "iam-auth-service",
    "fulfillment": "fulfillment-shipping-service",
}

PORTS = {"catalog": 8081, "order": 8083, "payment": 8084, "fulfillment": 8085, "ledger": 8086, "iam": 8087}


def setting(name: str, default: str) -> str:
    return os.environ.get(f"RELIABILITY_{name}") or default


def service(role: str) -> str:
    return setting(f"SERVICE_{role.upper()}", SERVICES[role])


def port(role: str) -> int:
    return int(setting(f"PORT_{role.upper()}", str(PORTS[role])))


def is_loopback(url: str) -> bool:
    host = urllib.parse.urlsplit(url).hostname or ""
    if host == "localhost" or host.endswith((".localhost", ".test")):
        return True
    try:
        return ipaddress.ip_address(host).is_loopback
    except ValueError:
        return False


def refusal(environment: str, url: str, scenario_id: str) -> str | None:
    if environment == "local" and not is_loopback(url):
        return f"the local profile needs a loopback target, not {url}; name the environment with --environment"
    if environment == "production" and scenario_id not in PRODUCTION_SAFE:
        return (f"refused in production: {scenario_id} writes data or disrupts the service; "
                f"only {', '.join(PRODUCTION_SAFE)} run there")
    return None
