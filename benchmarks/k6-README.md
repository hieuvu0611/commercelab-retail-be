# External `k6` Burst & Capacity Tests

Run these scripts strictly from an **external machine** (never from the app EC2 node) so the load generator does not compete for CPU or network with the services under test.

## Prerequisites
- Install `k6`: <https://grafana.com/docs/k6/latest/set-up/install-k6/>
- Ensure the target environment has seeded catalog data (`GET /api/v1/products?limit=10` returns `total > 0`).
- Both scripts send `User-Agent: CommerceLab-LoadTest-k6/1.0` so Cloudflare does not block the client with `403 error code: 1010`.

## Quick Start (safe low rate first)
```bash
BASE_URL=https://api.aestheticinfra.com/api/v1 \
SKU_ID=SKU-BOTTLE-BLUE-500ML \
BASE_RPS=10 PEAK_RPS=50 WARMUP=5s BURST=5s RECOVERY=5s MAX_VUS=64 \
./be/benchmarks/run-k6.sh burst
```

Step up gradually only after inspecting server CPU/RAM and error rates (ask before running high-rate soak/breakpoint/stress tests against shared environments):
```bash
BASE_URL=https://api.aestheticinfra.com/api/v1 \
BASE_RPS=20 PEAK_RPS=1000 WARMUP=15s BURST=5s RECOVERY=15s MAX_VUS=600 \
./be/benchmarks/run-k6.sh burst
```

Steady-rate capacity profile:
```bash
BASE_URL=https://api.aestheticinfra.com/api/v1 \
TARGET_RPS=100 DURATION=1m PRE_VUS=32 MAX_VUS=200 \
./be/benchmarks/run-k6.sh capacity
```

## Reading the Summary
- `dropped_iterations > 0`: the **client** (`k6`) ran out of VUs/CPU to maintain the offered arrival rate. Raise `MAX_VUS` or move `k6` to a larger host before blaming the server.
- `http_req_failed`: real non-2xx/timeout responses from Cloudflare/Ingress/services (threshold `< 1%`).
- `http_req_duration p(95)`: end-to-end latency including TLS and edge routing (threshold `< 500 ms`).
- Raw JSON summaries are saved under `be/benchmarks/results/k6-<mode>-<timestamp>.json`.
