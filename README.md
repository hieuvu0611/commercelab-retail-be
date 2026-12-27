# CommerceLab Retail: backend

A retail shop backend built to learn deployment on: ten services, six kinds of data store, one reverse proxy. The storefront and backoffice portal live in [commercelab-retail-fe](https://github.com/hieuvu0611/commercelab-retail-fe) and are hosted on Vercel.

## The idea

A browser loads the shop from Vercel and calls the backend on four public host names. Everything else stays private.

```
Browser ──> Vercel (Next.js storefront and backoffice portal)
   │                 │ sign-in, register, password recovery
   ▼                 ▼
 Caddy (TLS, ports 80 and 443)
   ├── API_DOMAIN        ──> api-gateway ──> iam, catalogue, inventory, order, payment, fulfilment, ledger
   ├── BACKOFFICE_DOMAIN ──> backoffice-support-service
   ├── NOTIFY_DOMAIN     ──> notification-service (live stream)
   └── FILES_DOMAIN      ──> object storage (signed uploads and downloads)

 Services ──> PostgreSQL, MongoDB, Redis, Redpanda, OpenSearch, ClickHouse, object storage
```

Three ideas carry every stage:

1. **A release is a tag.** Every image of one release has the same version tag. Deploying means pointing the servers at a new tag; rolling back means pointing them at the old one.
2. **Migrations only add.** A database migration runs before the new version starts and is never reverted, so the old version must keep working on the new schema.
3. **A service is healthy when `/ready` says so.** Traffic reaches an instance only after that, and an instance drains for 5 seconds after `SIGTERM`.

## The rollout campaign

| Stage | What | State |
|---|---|---|
| 1 | One VPS, every data store in a container on it | Rehearsed on a CI runner with `.test` names. Never run on a real VPS or with real DNS. |
| 2 | Several VPS behind a load balancer | Never run. |
| 3 | Kubernetes, with manifests you write | Never run as part of this campaign. |
| 4 | EKS with managed data stores inside a VPC | Never run. |

Do not start a stage before you can deploy, break and recover the previous one without reading the instructions.

### Stage 1: one VPS

- **Why:** the smallest setup that is really on the internet. Every later stage is a change to one part of it.
- **You learn:** DNS, TLS certificates, firewalls, images, health checks, rolling replacement, backups and restore.
- **What changes:** nothing in the code. One `.env.production` on the server.
- **The repository provides:** `docker-compose.prod.yml` (complete on its own, literal values), `scripts/deploy.sh`, `verify-deploy.sh`, `rollback.sh`, `backup.sh`, `restore-drill.sh`, `restore.sh`, `alert-watch.sh`, `topology.py`, and the `Deploy rehearsal` workflow that runs the first deployment on a clean Ubuntu runner.
- **Missing:** a second machine. A server failure is a full outage.
- **Verify:** `scripts/verify-deploy.sh`, then one purchase in the browser.
- **Roll back:** `scripts/rollback.sh`. A release that fails its checks is rolled back by `deploy.sh` itself.

The exact steps are under [Stage 1 step by step](#stage-1-step-by-step).

### Stage 2: several VPS with load balancing

- **Why:** survive the loss of one application server and release without depending on a single machine.
- **You learn:** private networking, load balancer health checks, a registry, shared state versus per-instance state.
- **What changes:** one server holds the data stores, two or more run the services, a load balancer sits in front. Images are built once and pulled.
- **The repository provides:** versioned images pushed by CI, `/ready` on every service, graceful shutdown, `X-Served-By` headers and `topology.py --url` to see which machine answered.
- **Missing:** a Compose file for a data-only host and one for an application-only host; the host names `postgres`, `mongodb`, `redis`, `redpanda`, `opensearch`, `clickhouse` and `object-storage` are written literally in `docker-compose.prod.yml` and in the service URLs, so they need your private addresses. Data store ports must be opened on the private network only. `deploy.sh` deploys one host and runs migrations there. The load balancer's address must be in `TRUSTED_PROXY_CIDRS`. Certificates must end at the load balancer or be shared. Run one instance in total of `notification-service` and `backoffice-support-service` (see the table below).
- **Verify:** `topology.py --url` shows every server; stop one application server and watch requests continue.
- **Roll back:** deploy the previous tag on each server.

### Stage 3: Kubernetes

- **Why:** the scheduler does what you did by hand in stage 2: placement, restarts, rolling updates.
- **You learn:** Deployments, Services, Ingress, probes, Secrets, ConfigMaps, Jobs, requests and limits.
- **What changes:** Compose is replaced by manifests you write. Caddy is replaced by an Ingress.
- **The repository provides:** the images and the per-service table below. `k8s/` and `k8s-local-kind/` hold older local lab manifests; they are not maintained by this rollout and you do not need them.
- **Missing:** your manifests.
- **Your Ingress must:** answer 404 for `/metrics`, `/ready`, `/instance` and `/internal/` paths (Caddy does this today, in `deploy/Caddyfile`), keep long responses open for the notification stream without buffering, and be the only address in `TRUSTED_PROXY_CIDRS`.
- **Verify:** `scripts/verify-deploy.sh <api-url>` with `--backoffice`, `--notification` and `--files`.
- **Roll back:** set the previous image tag (`kubectl rollout undo`); run no down migration.

### Stage 4: EKS with data stores in a VPC

- **Why:** the databases are the hardest part to run yourself.
- **You learn:** VPC subnets, security groups, IAM, ECR, managed databases, secret managers.
- **What changes:** RDS, a managed MongoDB, ElastiCache, a managed Kafka and Amazon S3 replace the containers, in private subnets.
- **The repository provides:** every store address comes from an environment variable, and an empty `S3_ENDPOINT` means Amazon S3.
- **Missing, check before you buy anything:** Redis connections have no TLS (a password is supported); Kafka connections have no TLS and no SASL; OpenSearch connections have no authentication; S3 needs a static access key, not an IAM role; a managed MongoDB-compatible database is untested; the PostgreSQL schemas and roles that `scripts/init-postgres-roles.sh` creates must be created once on the new server; existing data must be moved.
- **Verify:** `/ready` of every pod, then the checks of stage 3.
- **Roll back:** keep the previous data store until the new one has been restored into and checked.

## Services

Image names are `<registry>/<name>:<tag>`. Every service answers `GET /health` (the process is alive) and `GET /ready` (its dependencies answer). Use `/ready` as the readiness probe and `/health` as the liveness probe.

| Image | Port | More than one instance | Why |
|---|---|---|---|
| `api-gateway` | 8080 | yes, runs 2 | limits are counted in Redis |
| `iam-auth-service` | 8087 | not tried | runs two only for a moment during a release |
| `catalog-pricing-service` | 8081 | yes, runs 2 | each instance rebuilds the search index |
| `inventory-warehouse-service` | 8082 | not tried | runs two only for a moment during a release |
| `order-checkout-service` | 8083 | yes, runs 2 | |
| `payment-service` | 8084 | not tried | each instance runs the refund worker |
| `fulfillment-shipping-service` | 8085 | not tried | runs two only for a moment during a release |
| `ledger-reconciliation-service` | 8086 | not tried | runs two only for a moment during a release |
| `notification-service` | 8089 | no | live streams are held in memory; a second instance misses events for the other's users |
| `backoffice-support-service` | 8088 | no | monitoring state is held in memory |
| `db-migrate` | none | run once per release | a Job, not a service: run it and wait before rolling out. It needs the nine `DATABASE_URL_*` variables |

The images set `GOMAXPROCS=1`, so one Go instance uses at most one CPU core. Each instance opens at most 3 PostgreSQL connections (`DB_MAX_CONNS`), and PostgreSQL allows 60. Allow 45 seconds for termination.

### Environment variables

`docker-compose.prod.yml` holds the value of each one.

**All Go services:** `APP_ENV`, `CORS_ALLOWED_ORIGINS`, `EXPOSE_INSTANCE_HEADERS`, `FAULT_INJECTION_ENABLED`, `GOMAXPROCS`, `GOMEMLIMIT`, `SHUTDOWN_DRAIN_SECONDS`, `INTERNAL_SERVICE_TOKEN` (and `_PREVIOUS`), `JWT_ACCESS_SECRET` (and `_PREVIOUS`), `JWT_REFRESH_SECRET` (and `_PREVIOUS`). All but the gateway also read `DB_ACQUIRE_TIMEOUT`, `DB_STATEMENT_TIMEOUT`, `DB_LOCK_TIMEOUT` and `MIGRATE_ON_START`.

| Service | Also reads |
|---|---|
| `api-gateway` | `API_GATEWAY_PORT`, `REDIS_ADDR`, `TRUSTED_PROXY_CIDRS`, `GATEWAY_UPSTREAM_TIMEOUT`, `SEARCH_RATE_LIMIT_PER_MINUTE`, `ORDER_ADMISSION_PER_MINUTE`, `<NAME>_SERVICE_URL` of every service behind it |
| `iam-auth-service` | `IAM_AUTH_PORT`, `DATABASE_URL_IAM`, `REDIS_ADDR`, `REDPANDA_BROKERS`, `MFA_ENCRYPTION_KEY` (and `_PREVIOUS`), `MFA_REQUIRED`, `AUTH_REGISTER_LIMIT`, `AUTH_LOGIN_ADDRESS_LIMIT`, `PUBLIC_WEB_URL`, `SMTP_*`, `MAIL_FROM`, `BOOTSTRAP_ADMIN_EMAIL`, `BOOTSTRAP_ADMIN_PASSWORD` |
| `catalog-pricing-service` | `CATALOG_PRICING_PORT`, `DATABASE_URL_PRICING`, `MONGO_URI`, `MONGO_DATABASE`, `REDIS_ADDR`, `OPENSEARCH_URL`, `S3_ENDPOINT`, `S3_PUBLIC_ENDPOINT`, `S3_AUTO_CREATE_BUCKET`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `INVENTORY_SERVICE_URL`, `ORDER_SERVICE_URL`, `IAM_SERVICE_URL` |
| `inventory-warehouse-service` | `INVENTORY_WAREHOUSE_PORT`, `DATABASE_URL_INVENTORY`, `REDPANDA_BROKERS`, `FULFILLMENT_SERVICE_URL` |
| `order-checkout-service` | `ORDER_CHECKOUT_PORT`, `DATABASE_URL_ORDERS`, `MONGO_URI`, `MONGO_DATABASE`, `REDIS_ADDR`, `REDPANDA_BROKERS`, `IAM_SERVICE_URL`, `CATALOG_SERVICE_URL`, `INVENTORY_SERVICE_URL`, `PAYMENT_SERVICE_URL`, `FULFILLMENT_SERVICE_URL` |
| `payment-service` | `PAYMENT_PORT`, `DATABASE_URL_PAYMENTS`, `REDPANDA_BROKERS`, `ORDER_SERVICE_URL`, `PAYMENT_WEBHOOK_SECRET` (and `_PREVIOUS`), `ALLOW_SIMULATED_PAYMENTS`, `LOCAL_PAYMENT_ENABLED`, `LOCAL_PAYMENT_DELAY_MS`, `LOCAL_PAYMENT_FAILURE_PERCENT`, `PAYMENT_SIMULATOR_ENABLED` |
| `fulfillment-shipping-service` | `FULFILLMENT_SHIPPING_PORT`, `DATABASE_URL_FULFILLMENT`, `MONGO_URI`, `MONGO_DATABASE`, `REDIS_ADDR`, `REDPANDA_BROKERS`, `INVENTORY_SERVICE_URL`, `DELIVERY_PROMISE_DAYS`, `CARRIER_WEBHOOK_SECRET` (and `_PREVIOUS`) |
| `ledger-reconciliation-service` | `LEDGER_RECONCILIATION_PORT`, `DATABASE_URL_LEDGER`, `REDPANDA_BROKERS`, `S3_ENDPOINT`, `S3_PUBLIC_ENDPOINT`, `S3_AUTO_CREATE_BUCKET`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` |
| `notification-service` | `NOTIFICATION_PORT`, `DATABASE_URL_NOTIFICATIONS`, `REDPANDA_BROKERS`, `IAM_SERVICE_URL`, `ORDER_SERVICE_URL`, `INVENTORY_SERVICE_URL`, `BACKOFFICE_SERVICE_URL`, `SMTP_*`, `MAIL_FROM` |

`backoffice-support-service` is not a Go service. It reads `APP_ENV`, `BACKOFFICE_SUPPORT_PORT`, `CORS_ALLOWED_ORIGINS`, `EXPOSE_INSTANCE_HEADERS`, `SHUTDOWN_DRAIN_SECONDS`, `NODE_OPTIONS`, `UV_THREADPOOL_SIZE`, `JWT_ACCESS_SECRET` (and `_PREVIOUS`), `INTERNAL_SERVICE_TOKEN` (and `_PREVIOUS`), `DATABASE_URL_SUPPORT`, `DB_STATEMENT_TIMEOUT`, `DB_LOCK_TIMEOUT`, `CLICKHOUSE_URL`, `CLICKHOUSE_DB`, `CLICKHOUSE_USER`, `CLICKHOUSE_PASSWORD`, `RELIABILITY_RUNS_ENABLED`, `MONITOR_EXPECTED_INSTANCES`, `API_GATEWAY_URL` and the `*_SERVICE_URL` of the services it calls.

### Images

Build them all on a machine with Docker and a filled `.env.production`:

```bash
IMAGE_TAG=v1 docker compose -f docker-compose.prod.yml --env-file .env.production build
IMAGE_TAG=v1 docker compose -f docker-compose.prod.yml --env-file .env.production push
```

Or let CI do it: add the repository secrets `REGISTRY` (for example `ghcr.io/<owner>`), `REGISTRY_USERNAME` and `REGISTRY_PASSWORD`. Every push to `master` then pushes all images tagged with the commit hash, and pushing a git tag `v1.2.3` pushes them tagged `v1.2.3`. Without the secrets the job does nothing, and it has never pushed to a registry yet. The images are built for x86-64.

## Stage 1 step by step

### 1. Decide the names

Choose the Vercel project name first, because the backend only accepts browser calls from that exact host. The examples use `myshop.vercel.app` and `your-domain.com`.

| Setting | Example | Where it runs |
|---|---|---|
| `SHOP_DOMAIN` | `myshop.vercel.app` (or a custom domain attached to Vercel) | Vercel |
| `API_DOMAIN` | `api.your-domain.com` | VPS |
| `BACKOFFICE_DOMAIN` | `ops.your-domain.com` | VPS |
| `NOTIFY_DOMAIN` | `events.your-domain.com` | VPS |
| `FILES_DOMAIN` | `files.your-domain.com` | VPS |

You need a domain you control for the four VPS names.

### 2. Rent the server

- Ubuntu 24.04 LTS, x86-64, with a public IPv4 address.
- 4 vCPU, 8 GB RAM, 80 GB SSD. Images are built on the server, so do not go below this.
- In the provider firewall allow inbound 22, 80 and 443 (TCP) and 443 (UDP) only.

### 3. DNS

Create four `A` records pointing to the server: `api`, `ops`, `events`, `files`. Wait until each resolves:

```bash
getent ahostsv4 api.your-domain.com
```

Do not create an `AAAA` record unless the server answers on IPv6.

### 4. Prepare the server

Sign in as a user with `sudo`.

```bash
sudo apt-get update
sudo apt-get install -y git curl openssl python3 cron tmux
curl -fsSL https://get.docker.com | sudo sh
sudo usermod -aG docker "$USER"
```

Sign out and in again, then check that `docker compose version` reports 2.24 or newer.

With 8 GB of RAM, add swap so that an image build cannot run the machine out of memory:

```bash
sudo fallocate -l 4G /swapfile
sudo chmod 600 /swapfile
sudo mkswap /swapfile
sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
```

### 5. Get the code

```bash
sudo mkdir -p /opt/commercelab /var/backups/commercelab
sudo chown "$USER" /opt/commercelab /var/backups/commercelab
git clone https://github.com/hieuvu0611/commercelab-retail-be.git /opt/commercelab/be
cd /opt/commercelab/be
```

The repository is public, so no credentials are needed. If you make it private, give the server a read-only deploy key instead of a personal token:

```bash
ssh-keygen -t ed25519 -f ~/.ssh/commercelab_be -N ''
cat ~/.ssh/commercelab_be.pub
```

Add the printed key under the repository's Settings, Deploy keys, without write access, then:

```bash
GIT_SSH_COMMAND='ssh -i ~/.ssh/commercelab_be' git clone git@github.com:hieuvu0611/commercelab-retail-be.git /opt/commercelab/be
git -C /opt/commercelab/be config core.sshCommand 'ssh -i ~/.ssh/commercelab_be'
```

### 6. Create `.env.production`

This copies the example and generates every secret and password:

```bash
umask 077
while IFS= read -r line; do
  case "$line" in
    *=REPLACE_WITH_RANDOM_*) printf '%s=%s\n' "${line%%=*}" "$(openssl rand -hex 32)" ;;
    *) printf '%s\n' "$line" ;;
  esac
done < .env.production.example > .env.production
```

Edit it with `nano .env.production` and change these lines:

```
IMAGE_REGISTRY=commercelab
SHOP_DOMAIN=myshop.vercel.app
API_DOMAIN=api.your-domain.com
BACKOFFICE_DOMAIN=ops.your-domain.com
NOTIFY_DOMAIN=events.your-domain.com
FILES_DOMAIN=files.your-domain.com
ACME_EMAIL=you@your-domain.com
SERVER_IP=203.0.113.10
S3_ACCESS_KEY=shopstorage
BOOTSTRAP_ADMIN_EMAIL=you@your-domain.com
BOOTSTRAP_ADMIN_PASSWORD=REPLACE_WITH_ADMIN_PASSWORD
ALLOW_SIMULATED_PAYMENTS=true
```

- Replace `REPLACE_WITH_ADMIN_PASSWORD` with your own password of at least 12 characters; preflight refuses the placeholder.
- `ALLOW_SIMULATED_PAYMENTS=true` is for a server that takes no real money: orders are paid by a simulation.
- Leave `CADDY_CERTIFICATES=public`, so certificates come from Let's Encrypt.
- Copy the finished file to a safe place off the server.

### 7. Deploy

```bash
tmux
scripts/deploy.sh v1 --build
```

The first build takes a long time; `tmux` keeps it running if SSH drops. The command ends by listing every container and `Deployed v1`. If preflight fails, nothing was changed: fix the reported line and run it again.

Then check from your own computer, in a clone of the repository:

```bash
scripts/verify-deploy.sh https://api.your-domain.com --backoffice https://ops.your-domain.com \
  --notification https://events.your-domain.com --files https://files.your-domain.com
```

### 8. Load demo data

A new installation has an empty catalogue.

```bash
scripts/load-demo-catalogue.sh
```

It loads about 30 products with prices and stock, creates no account, and refuses to run unless `ALLOW_SIMULATED_PAYMENTS=true`.

### 9. Deploy the storefront on Vercel

Import the `commercelab-retail-fe` repository as a Next.js project with the name from step 1, and set for Production:

| Variable | Value |
|---|---|
| `NEXT_PUBLIC_API_BASE_URL` | `https://api.your-domain.com/api/v1` |
| `NEXT_PUBLIC_BACKOFFICE_API_BASE_URL` | `https://ops.your-domain.com/api/v1` |
| `NEXT_PUBLIC_NOTIFICATION_API_BASE_URL` | `https://events.your-domain.com` |
| `NEXT_PUBLIC_MOCK_MODE` | `false` |
| `NEXTAUTH_URL` | `https://myshop.vercel.app` |
| `NEXTAUTH_SECRET` | a new value from `openssl rand -base64 32` |

`NEXT_PUBLIC_*` values are compiled into the build, so redeploy after changing one. Preview deployments have other host names, which the backend refuses.

Check the storefront from your computer:

```bash
scripts/verify-deploy.sh https://api.your-domain.com --web https://myshop.vercel.app
```

### 10. First sign-in

Open `https://myshop.vercel.app/admin/login`, sign in with the bootstrap administrator and set up the second factor with an authenticator app. Keep the recovery codes. Then empty both `BOOTSTRAP_ADMIN_EMAIL` and `BOOTSTRAP_ADMIN_PASSWORD` in `.env.production`: the identity service refuses to start when only one of them is set.

Register a customer in the shop and place one order.

### 11. Release, break, roll back, restore

This is the part you are here to learn.

```bash
git pull
scripts/deploy.sh "$(git rev-parse --short HEAD)" --build
scripts/topology.py --project commercelab-prod --url https://api.your-domain.com
scripts/rollback.sh
scripts/backup.sh
scripts/restore-drill.sh /var/backups/commercelab/<timestamp>
```

Then add the cron jobs for backup, retention, alerts and restarting a service that hangs. Alerts, incident handling, secret rotation and restore are in [docs/deployment.md](docs/deployment.md).

## Sign-in limits with a storefront on Vercel

Signing in, registering and password recovery go from Vercel's servers to the API, so the API sees Vercel's addresses instead of the visitor's.

- Registration is limited to 20 per address in 15 minutes (`AUTH_REGISTER_LIMIT` in `docker-compose.prod.yml`), which visitors now share.
- Sign-in is blocked for 15 minutes after 5 failures for one email from one address. Because addresses are shared, someone who knows an email can lock it out through the shop.
- Keep `AUTH_LOGIN_ADDRESS_LIMIT` at `0`: a limit per address would block every visitor at once.

A shop with real customers needs the storefront to send the visitor's address in a header the gateway accepts only with a shared secret. Neither side does that yet. Do not add Vercel address ranges to `TRUSTED_PROXY_CIDRS`: other Vercel projects use the same addresses.

## Local development

`docker-compose.yml` is the local lab (`scripts/local-lab.sh`). Tests: `make test && make build`.
