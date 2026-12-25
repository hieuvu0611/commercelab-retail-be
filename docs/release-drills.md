# Release drills

Four scenarios of `benchmarks/run-scenarios.sh`. Each one first proves that the fault happened and reports `ERROR` otherwise. All are refused in the `production` profile: run them on the kind lab or a staging server.

| Scenario | Target | What it disturbs |
|---|---|---|
| `bad-release-rollback` | Compose server or Kubernetes | releases a version that never becomes ready |
| `hpa-scale-out` | Kubernetes | read load until the autoscaler adds a pod |
| `node-drain` | Kubernetes, 2 or more workers | evicts every pod of one worker |
| `migration-compatibility` | Compose | applies the next release's migrations, which are not reverted |

Settings are environment variables, or lines in `benchmarks/.env.<profile>`.

## Kubernetes lab

`scripts/k8s-lab.sh up` creates one control plane and two workers, keeps the data stores off `commercelab-k8s-lab-worker2` and installs metrics-server. Images are loaded onto every node, so it needs considerably more disk than a single-node cluster.

```bash
export RELIABILITY_URL=http://127.0.0.1:38080
export RELIABILITY_KUBECTL="kubectl --context kind-commercelab-k8s-lab"
benchmarks/run-scenarios.sh local bad-release-rollback
benchmarks/run-scenarios.sh local hpa-scale-out
benchmarks/run-scenarios.sh local node-drain
```

`RELIABILITY_KUBECTL` must contain `--context`; the current context is never used.

- `bad-release-rollback` points the gateway's readiness probe at a path that never succeeds, expects the rollout to stall while the old pods serve every request, then runs `kubectl rollout undo`.
- `hpa-scale-out` sends 10 times `RELIABILITY_RPS` for up to 4 minutes. Change the rate with `RELIABILITY_HPA_RPS` and the autoscaler with `RELIABILITY_HPA`. It reports `ERROR` unless CPU went more than 10% above the target. The autoscaler must be below its maximum when the drill starts, so wait for it to scale back between runs.
- `node-drain` raises the three autoscalers to 2 replicas, drains a worker that holds no data store, then uncordons it and restores the autoscalers. Services with one replica that sit on that worker are unavailable while they move, and the lab's Prometheus loses its history if it is there.

## Bad release on a Compose server

The server needs two releases recorded in `.deploy/` and images in a registry, because `deploy.sh` pulls them. Publish a tag whose gateway can never become ready, without building anything:

```bash
REGISTRY=ghcr.io/<owner>
GOOD=$(sed -n 's/^IMAGE_TAG=//p' .deploy/current)
for service in catalog-pricing-service inventory-warehouse-service order-checkout-service payment-service \
  fulfillment-shipping-service ledger-reconciliation-service iam-auth-service backoffice-support-service \
  notification-service db-migrate; do
  docker pull "$REGISTRY/$service:$GOOD"
  docker tag "$REGISTRY/$service:$GOOD" "$REGISTRY/$service:drill-unready"
  docker push "$REGISTRY/$service:drill-unready"
done
docker tag "$REGISTRY/db-migrate:$GOOD" "$REGISTRY/api-gateway:drill-unready"
docker push "$REGISTRY/api-gateway:drill-unready"
```

Run on the server itself. The drill refuses to start when `RELIABILITY_KUBECTL` is also set:

```bash
export RELIABILITY_URL=https://api.staging.example.com
export RELIABILITY_COMPOSE="docker compose --project-directory . -f docker-compose.yml -f docker-compose.prod.yml --env-file .env.production --profile app"
export RELIABILITY_BAD_RELEASE_TAG=drill-unready
export RELIABILITY_RELEASE_ENV_FILE=.env.production
benchmarks/run-scenarios.sh staging bad-release-rollback
```

The drill runs `deploy.sh drill-unready`, expects it to switch, fail its checks and return to the previous images, then runs `rollback.sh` twice so the recorded releases end as they started. The site has short gaps during each switch. If the drill reports that it could not restore the release, run `scripts/deploy.sh <good-tag>` at once.

## Migration compatibility

Two checks cover the rule that the previous version must keep working after new migrations.

**Static, in CI.** `go test ./benchmarks/` fails on a migration newer than the baseline in `benchmarks/migration_safety_test.go` that drops or renames, truncates, builds or drops an index without `CONCURRENTLY` on an existing table, adds a `NOT NULL` column without `DEFAULT`, sets `NOT NULL` or changes a column type. It reads the `Up` section only. After reviewing a deliberate contract migration, add it to `reviewedMigrations` with the reason. A service added later is checked from its first migration.

**Live, before a release.** With the current release running, apply only the next release's migrations:

```bash
export RELIABILITY_NEXT_MIGRATE_COMMAND="env IMAGE_TAG=<next-tag> $RELIABILITY_COMPOSE run --rm --no-deps migrate"
benchmarks/run-scenarios.sh staging migration-compatibility
```

It requires that a schema version advanced and that no application container changed, then places a real order on the old version. It writes a test buyer and an order, and leaves the database migrated. It reports `ERROR` when the next release has no new migration.

## Admin page

With `--watch`, the runner offers the drills it has settings for. The reliability page does not list `migration-compatibility` yet, so run that one from the command line.
