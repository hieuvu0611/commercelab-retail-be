# Deploying to one Linux server with Docker Compose

Kubernetes stays the local kind lab (`scripts/k8s-lab.sh`). Production is one server running `docker-compose.yml` plus `docker-compose.prod.yml`. For a first server with the storefront on Vercel, follow [first-vps.md](first-vps.md).

## What runs where

| Public hostname (variable) | Goes to |
|---|---|
| `SHOP_DOMAIN` | Next.js storefront and backoffice portal (`frontend:3000`) |
| `API_DOMAIN` | API gateway (`api-gateway:8080`) |
| `BACKOFFICE_DOMAIN` | backoffice BFF (`backoffice-support-service:8088`) |
| `NOTIFY_DOMAIN` | notification stream (`notification-service:8089`) |
| `FILES_DOMAIN` | object storage, used by signed upload and download links |

With `FRONTEND_HOSTING=external` the storefront is hosted elsewhere: `SHOP_DOMAIN` is its public host name (used for CORS and links in mail), no frontend image is built, pulled or run, Caddy requests no certificate for it, and `docker-compose.external-frontend.yml` is added. When switching a server that already runs the frontend, remove that container once with `docker rm -f commercelab-prod-frontend-1`.

`CADDY_CERTIFICATES=local` makes Caddy sign certificates with its own authority and accepts `.test` host names. It is for rehearsals; browsers do not trust those certificates.

Only Caddy publishes ports (80 and 443). It obtains and renews TLS certificates from Let's Encrypt, adds HSTS and answers 404 to `/metrics` and `/internal/` paths. Data stores are reachable only inside the Compose network.

The Compose network is `172.30.0.0/24`. Caddy is `172.30.0.2` and the frontend `172.30.0.3`. The gateway trusts `X-Forwarded-For` from those two addresses only, and Caddy accepts it from the frontend only, so sign-in rate limits see the visitor's address. If that subnet collides with your host network, change it in `docker-compose.prod.yml`, `deploy/Caddyfile` and `TRUSTED_PROXY_CIDRS` together.

## 1. Prepare the server (once)

- Linux x86-64, at least 8 GB RAM, 4 vCPU and 40 GB disk.
- Docker Engine with Compose 2.24.4 or newer, plus `git`, `curl` and `openssl`.
- Firewall or cloud security group: allow 22, 80 and 443 only. Docker bypasses `ufw` for published ports, so use the provider firewall too.
- DNS: five `A` records, one per hostname above, pointing to the server.

```bash
sudo mkdir -p /opt/commercelab /var/backups/commercelab
sudo chown "$USER" /opt/commercelab /var/backups/commercelab
git clone https://github.com/hieuvu0611/commercelab-retail-be.git /opt/commercelab/be
git clone https://github.com/hieuvu0611/commercelab-retail-fe.git /opt/commercelab/fe
cd /opt/commercelab/be
```

## 2. Create `.env.production` (once)

This command copies the example and fills every random secret and password:

```bash
umask 077
while IFS= read -r line; do
  case "$line" in
    *=REPLACE_WITH_RANDOM_*) printf '%s=%s\n' "${line%%=*}" "$(openssl rand -hex 32)" ;;
    *) printf '%s\n' "$line" ;;
  esac
done < .env.production.example > .env.production
```

Then edit `.env.production`:

| Variable | Value |
|---|---|
| `IMAGE_REGISTRY` | for example `ghcr.io/<owner>`; use `commercelab` when you build on the server |
| `*_DOMAIN`, `ACME_EMAIL` | your hostnames and the address Let's Encrypt may mail |
| `SERVER_IP` | optional; preflight then checks that DNS points there |
| `S3_ACCESS_KEY` | any name, for example `shopstorage` |
| `BOOTSTRAP_ADMIN_EMAIL`, `BOOTSTRAP_ADMIN_PASSWORD` | the first administrator; empty both after the first sign-in, because the identity service refuses to start when only one is set |
| `SMTP_*`, `MAIL_FROM` | needed for order mail and password recovery; empty turns them off |

Store a copy of `.env.production` somewhere safe and off the server. Without `MFA_ENCRYPTION_KEY` a restored database cannot verify anyone's second factor.

Every value is checked by the preflight, and again by each Go service at start-up because `APP_ENV=production`: placeholders, example and default passwords, secrets shorter than 32 characters, repetitive or reused values, non-public CORS origins and test switches are refused. Database passwords are placed inside URLs, so keep them to letters, digits and `. _ ~ -`.

Payments: no real payment provider is integrated. To exercise checkout on a server that takes no real money, set `ALLOW_SIMULATED_PAYMENTS=true` and `LOCAL_PAYMENT_ENABLED=true`. Orders are then paid by a simulation that collects nothing, so never do this on a shop that ships goods. `PAYMENT_SIMULATOR_ENABLED`, which lets the shopper choose the outcome, is always refused in production.

## 3. First deployment

A tag names one release. Use a version or a commit hash; `latest` is refused.

### Option A: build on the server

```bash
TAG=$(git rev-parse --short HEAD)
scripts/build-frontend.sh /opt/commercelab/fe "$TAG"
scripts/deploy.sh "$TAG" --build
```

### Option B: pull from a registry

The CI job `Push images` pushes the backend images, tagged with the full commit hash, on every push to `master` when the repository has the secrets `REGISTRY`, `REGISTRY_USERNAME` and `REGISTRY_PASSWORD`. `REGISTRY` is the same value as `IMAGE_REGISTRY`. CI does not build the frontend: run this on any machine with Docker and a filled env file.

```bash
docker login <registry-host>
scripts/build-frontend.sh ../fe <tag> --push
```

`NEXT_PUBLIC_*` values are compiled into the frontend image, so rebuild it after changing a hostname. The default platform is `linux/amd64`; set `BUILD_PLATFORM=linux/arm64` for an ARM server.

On the server:

```bash
docker login <registry-host>
scripts/deploy.sh <tag>
```

### What `deploy.sh` does

1. Builds or pulls the images of the new tag.
2. Runs `scripts/preflight.sh` (env values, file permissions, disk space, published ports, DNS, certificate expiry).
3. Starts the data stores and waits until they are healthy.
4. Takes a backup (not on the first deployment).
5. Runs the database migrations.
6. Switches the application containers, waits for their health checks, reloads Caddy and runs `scripts/verify-deploy.sh`.
7. If step 6 fails, switches back to the previous tag.

`--dry-run` prints the commands without running them. The released tags are recorded in `.deploy/current` and `.deploy/previous`.

## 4. Check a deployment

```bash
scripts/verify-deploy.sh https://api.your-domain.com --env-file .env.production
```

It sends only read requests and one empty sign-in request, prints PASS, FAIL or SKIP per check and exits non-zero on any FAIL. Run it from your own computer as well: the closed-port check is only meaningful from outside the server.

```bash
scripts/verify-deploy.sh https://api.your-domain.com --web https://shop.your-domain.com \
  --backoffice https://ops.your-domain.com --notification https://events.your-domain.com \
  --files https://files.your-domain.com
```

A new installation has an empty catalogue. On a server with `ALLOW_SIMULATED_PAYMENTS=true`, `scripts/load-demo-catalogue.sh` loads demo products and stock; it creates no account. The demo account and voucher seeds refuse to run in production. Unless `MFA_REQUIRED=false`, staff set up a second factor at first sign-in.

Day-to-day commands go through the wrapper, which selects the released tags:

```bash
scripts/prod-compose.sh ps
scripts/prod-compose.sh logs -f --tail 100 api-gateway
```

## 5. Update

```bash
cd /opt/commercelab/be
git pull
git -C ../fe pull
TAG=$(git rev-parse --short HEAD)
scripts/build-frontend.sh ../fe "$TAG"
scripts/deploy.sh "$TAG" --build --frontend-tag "$TAG"
```

With a registry: `scripts/deploy.sh <tag> --frontend-tag <tag>`. Without `--frontend-tag` the running frontend is kept.

## 6. Roll back

```bash
scripts/rollback.sh
```

This restarts the previous images. It does **not** undo database migrations, so every migration must keep the previous release working (add first, remove in a later release). If a migration broke the data, run `scripts/rollback.sh` first and then restore the backup taken before it (section 8). In the other order the restore applies the bad migration again. Keep the previous images: do not run `docker image prune -a` right after a release.

## 7. Backups

```bash
scripts/backup.sh
```

One backup holds PostgreSQL, MongoDB and the object storage files, with checksums. Settings in `.env.production`:

| Variable | Meaning |
|---|---|
| `BACKUP_DIR` | target directory |
| `BACKUP_KEEP` | number of backups kept |
| `BACKUP_PASSPHRASE_FILE` | file with a passphrase; files are then encrypted with AES-256. Keep a copy off the server |
| `BACKUP_OFFSITE_COMMAND` | command run afterwards with `BACKUP_PATH` set; keep it in single quotes, for example `'rsync -a "$BACKUP_PATH" user@host:/backups/'` |

Redis, Redpanda, OpenSearch and ClickHouse are not backed up. PostgreSQL and MongoDB are each consistent on their own, not with each other, and files uploaded during the run may be missed.

Schedule it with `crontab -e`:

```cron
15 2 * * * /opt/commercelab/be/scripts/backup.sh >> /var/backups/commercelab/backup.log 2>&1
0 9 * * * /opt/commercelab/be/scripts/backup-age.sh
```

`backup-age.sh` exits non-zero when the newest backup is older than 26 hours (`--max-hours`). Connect its output to whatever alerts you.

### Restore drill (do this monthly)

```bash
scripts/restore-drill.sh /var/backups/commercelab/<timestamp>
```

It restores into two throwaway containers without network, compares PostgreSQL row counts, MongoDB document counts and the number of stored files with what was recorded at backup time, and removes the containers. The running system is not touched.

## 8. Restore

This replaces all current data. Take a backup of the current state first. After the data is restored, the migrations of the running release are applied before the application starts.

```bash
scripts/backup.sh
scripts/restore.sh /var/backups/commercelab/<timestamp> --yes-replace-all-data
scripts/verify-deploy.sh https://api.your-domain.com --env-file .env.production
```

On a new server: follow sections 1 and 2 with the saved `.env.production`, deploy once, then run the restore.

## 9. Alerts

`scripts/alert-watch.sh` checks every container (missing, stopped, unhealthy, restarted by itself), `/ready` of every service, parked outbox rows and dead letters, outbox age and consumer lag from `/metrics`, disk, memory, the served certificates and the age of the newest backup. It queries the services from inside their containers, so nothing needs a published port.

Set `ALERT_WEBHOOK_URL` in `.env.production`, send a test, then schedule it:

```bash
scripts/alert-watch.sh --test
```

```cron
*/2 * * * * /opt/commercelab/be/scripts/alert-watch.sh >> /var/backups/commercelab/alerts.log 2>&1
```

The webhook receives a JSON `POST` with `status` (`firing`, `resolved`, `test`), `alert`, `summary`, `host`, `time`, and the same sentence in `text` (Slack) and `content` (Discord). For Telegram use `https://api.telegram.org/bot<token>/sendMessage?chat_id=<id>` as the URL.

A firing alert is sent once, repeated every `ALERT_REPEAT_HOURS` (6, `0` for never) and followed by one `resolved` message. A notification that cannot be delivered is retried on the next run. Readiness, container, metrics and certificate failures must be seen `ALERT_CONSECUTIVE_FAILURES` (2) times in a row. When a value cannot be read, its alert stays open.

| Variable | Default |
|---|---|
| `ALERT_OUTBOX_AGE_SECONDS` | 300 |
| `ALERT_CONSUMER_LAG` | 1000 |
| `ALERT_DISK_PERCENT` | 85 |
| `ALERT_MEMORY_PERCENT` | 90 |
| `ALERT_CERT_DAYS` | 14 |
| `ALERT_BACKUP_HOURS` | 26 |
| `ALERT_RESTART_HOLD_MINUTES` | 30 |
| `ALERT_CERT_ADDRESS` | `127.0.0.1:443` |
| `ALERT_HOST_NAME` | the server's host name |
| `ALERT_STUCK_MINUTES` | 10 |

The watcher runs on the server it watches, so it cannot report that the server or cron is down. Also point an external uptime check at `https://<API_DOMAIN>/health`.

## 10. When an alert fires

Run the commands in `/opt/commercelab/be`. `scripts/prod-compose.sh` is written `pc` below (`alias pc=scripts/prod-compose.sh`).

| Alert | Meaning | What to do |
|---|---|---|
| `watcher-stuck` | an earlier watcher run hangs, usually on a Docker daemon that stopped answering | `ps aux \| grep alert-watch`, `systemctl status docker`; kill the old run, then restart Docker if `docker ps` hangs |
| `docker` | the Docker daemon does not answer | `systemctl status docker`, `journalctl -u docker -n 100`, `df -h`; `sudo systemctl restart docker` |
| `container:<service>` | the container is missing, stopped or unhealthy | `pc ps -a`, `pc logs --tail 200 <service>`, `pc up -d --no-build --no-deps <service>` |
| `restart:<service>` | the process died and Docker started it again | `pc logs --tail 300 <service>` for the panic or fatal line; `docker inspect -f '{{.State.OOMKilled}}' $(pc ps -q <service>)` shows whether the memory limit killed it |
| `ready:<service>` | a dependency of the service is unavailable | `pc exec <service> wget -qO- http://127.0.0.1:<port>/ready` names it (ports 8080 to 8089 are listed in `docker-compose.yml`); then check that data store with `pc ps` and `pc logs` |
| `metrics:<service>` | queue values cannot be read, often because PostgreSQL is slow or down | `pc exec <service> wget -qO- http://127.0.0.1:<port>/metrics`, `pc logs --tail 100 <service> postgres` |
| `outbox-parked:<schema>.outbox_events` | events can never be published; later events of the same order or user wait behind them | read the reason, fix it, replay (below) |
| `outbox-backlog:<schema>.outbox_events` | events are not leaving the database | `pc ps redpanda`, `pc logs --tail 100 redpanda`, and the owning service's log for `publish failed` |
| `consumer-lag:<group>` | a consumer is slower than the producer or stuck | `pc exec redpanda rpk group describe <group>`, then the consuming service's log; restart it if offsets do not move |
| `dead-letter:<group>` | messages failed every retry | list them, fix the cause, replay (below) |
| `disk:<mount>` | little space is left; databases stop when it is full | `df -h`, `docker system df`, `du -sh /var/backups/commercelab`; remove old images except those in `.deploy/current` and `.deploy/previous`, lower `BACKUP_KEEP`, run retention (section 11) |
| `memory` | the server is close to swapping or killing processes | `docker stats --no-stream`, `free -h`; restart the growing service, then raise the server size or lower limits |
| `certificate:<domain>` | the certificate is missing or expires soon, so renewal is failing | `pc logs --tail 200 caddy`; check DNS, that ports 80 and 443 are open, and Let's Encrypt rate limits |
| `backup` | no recent backup | `tail -50 /var/backups/commercelab/backup.log`, `crontab -l`, run `scripts/backup.sh` by hand |

Outbox rows that are parked:

```bash
pc exec postgres psql -U postgres -d commerce_lab -c "SELECT event_id, event_type, last_error FROM orders.outbox_events WHERE status = 'PARKED'"
pc run --rm --no-deps --entrypoint sh migrate -c 'DLQ_DATABASE_URL="$DATABASE_URL_ORDERS" /app/dlq outbox-replay -table orders.outbox_events'
```

Use the variable of the schema in the alert: `DATABASE_URL_IAM`, `DATABASE_URL_INVENTORY`, `DATABASE_URL_ORDERS`, `DATABASE_URL_PAYMENTS` or `DATABASE_URL_FULFILLMENT`.

Dead letters:

```bash
pc run --rm --no-deps --entrypoint /app/dlq -e REDPANDA_BROKERS=redpanda:9092 migrate list -group <group>
pc run --rm --no-deps --entrypoint /app/dlq -e REDPANDA_BROKERS=redpanda:9092 migrate replay -group <group>
```

## 11. Retention

```bash
scripts/retention.sh
scripts/retention.sh --apply
```

Without `--apply` it only counts. It deletes in batches:

| Data | Deleted when | Variable (default days) |
|---|---|---|
| published outbox rows | published longer ago | `RETENTION_OUTBOX_DAYS` (14) |
| refresh and password reset tokens | expired longer ago | `RETENTION_TOKEN_DAYS` (30) |
| price quotes that no order refers to | expired longer ago | `RETENTION_QUOTE_DAYS` (30) |
| checkout idempotency keys | created longer ago | `RETENTION_IDEMPOTENCY_DAYS` (90) |
| processed events, delivery dedup, sent or skipped mail | older | `RETENTION_DEDUP_DAYS` (90) |
| notifications the user has read | older | `RETENTION_INBOX_DAYS` (365) |

Never deleted: the ledger, orders, payments and refunds, stock movements, audit logs, erasure records, unpublished or parked outbox rows, failed mail, and the payment and carrier webhook event ids (a signed notice carries no timestamp, so these ids are what stops it from being replayed). `RETENTION_BATCH_SIZE` (1000) sets the batch.

```cron
45 3 * * 0 /opt/commercelab/be/scripts/retention.sh --apply >> /var/backups/commercelab/retention.log 2>&1
```

## 12. Changing secrets

`scripts/rotate-secret.sh` changes these without signing anyone out or rejecting calls: `JWT_ACCESS_SECRET`, `JWT_REFRESH_SECRET`, `INTERNAL_SERVICE_TOKEN`, `PAYMENT_WEBHOOK_SECRET`, `CARRIER_WEBHOOK_SECRET`, `MFA_ENCRYPTION_KEY`. Each service also accepts the value in `<NAME>_PREVIOUS`, so during a rotation that variable holds the other accepted value.

```bash
scripts/rotate-secret.sh JWT_ACCESS_SECRET prepare
scripts/rotate-secret.sh JWT_ACCESS_SECRET activate
scripts/rotate-secret.sh JWT_ACCESS_SECRET finish
```

- `prepare` makes every service accept a new value that none uses yet. `activate` starts using it. `finish` drops the old one. Skipping the first step would let a restarted service sign with a value the others do not know.
- Services restart one at a time, so each is away for a few seconds, as in a release.
- `finish` waits 15 minutes after `activate` for the access secret and 7 days for the refresh secret.
- Webhook secrets: after `prepare`, change the value at the sender to the one in `<NAME>_PREVIOUS`, then `activate` and `finish`.
- `MFA_ENCRYPTION_KEY`: `finish` first re-encrypts every stored second factor and keeps the old key if one cannot be read. Keep the old key as long as you keep backups made before `finish`.
- `abort` undoes the last step. Aborting after an `activate` takes two calls, and the second waits as long as `finish` would, because the new value has been in use; for the MFA key it re-encrypts with the old key first. If a restart fails, fix the cause and run `apply`. The phase is recorded in `.deploy/rotation`.
- Use it only when the running release and the one `rollback.sh` would restore both know the `_PREVIOUS` variables.
- Store the new `.env.production` off the server afterwards.

Database role and root passwords are applied only when a data volume is first created. Editing the env file later does not change them. Change the password inside the database first (`ALTER ROLE ... PASSWORD`, `db.changeUserPassword`), then edit the file and deploy.

## 13. Failure scenarios and the admin page

1. Set `RELIABILITY_RUNS_ENABLED=true` in `.env.production` and deploy again.
2. Copy `benchmarks/.env.example` to `benchmarks/.env.production` and set `RELIABILITY_URL=https://$API_DOMAIN` and `RELIABILITY_REPORT_URL=https://$BACKOFFICE_DOMAIN/api/v1`.
3. Export `INTERNAL_SERVICE_TOKEN` and `PAYMENT_WEBHOOK_SECRET` with the values of `.env.production`.
4. Run a one-off selection, or keep a watcher running so the buttons on `/admin/reliability` work:

```bash
benchmarks/run-scenarios.sh production
benchmarks/run-scenarios.sh production --watch
```

The production profile runs only checks that do not stop or change anything. Outage, load and release drills need the local lab or a staging copy.

## 14. Which instance handled a request

Every service answers `GET /instance` inside the server network with its name, container, `IP:port`, version and start time. The version is baked into the image at build time.

With `EXPOSE_INSTANCE_HEADERS=true` every response also carries one `X-Served-By` header per hop. It discloses internal addresses, so switch it off on a shop with real customers.

```bash
curl -sD - -o /dev/null https://api.your-domain.com/api/v1/products | grep -i x-served-by
```

On the server, list every container with its address, version and health, then count who answers 20 requests:

```bash
scripts/topology.py --project commercelab-prod --url https://api.your-domain.com --expect-version v1.2.3
```

`API_GATEWAY_REPLICAS`, `CATALOG_REPLICAS` and `ORDER_REPLICAS` set how many instances run. Caddy rotates over the gateway instances and every service rotates over the instances behind a name. Rate limits and the order admission cap are counted per gateway instance, so they grow with the number of instances. A deploy and a rollback replace one service at a time: the new instances start next to the old ones and the old ones stop only after the new ones are ready. If they never become ready they are removed and the running ones stay. Both versions run side by side for a moment, so a migration must keep the previous version working.

In the local lab:

```bash
scripts/local-lab.sh scale 2
scripts/local-lab.sh topology
scripts/local-lab.sh roll
```

## Known limits

- One server: a release restarts containers, so there are a few seconds of errors.
- Server-rendered catalogue pages call the gateway without the visitor's address, so their rate limit is shared.
- Health checks and `verify-deploy.sh` do not place an order. Walk through a purchase in a browser after the first release.
