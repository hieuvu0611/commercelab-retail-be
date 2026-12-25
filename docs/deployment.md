# Deploying to one Linux server with Docker Compose

Kubernetes stays the local kind lab (`scripts/k8s-lab.sh`). Production is one server running `docker-compose.yml` plus `docker-compose.prod.yml`.

## What runs where

| Public hostname (variable) | Goes to |
|---|---|
| `SHOP_DOMAIN` | Next.js storefront and backoffice portal (`frontend:3000`) |
| `API_DOMAIN` | API gateway (`api-gateway:8080`) |
| `BACKOFFICE_DOMAIN` | backoffice BFF (`backoffice-support-service:8088`) |
| `NOTIFY_DOMAIN` | notification stream (`notification-service:8089`) |
| `FILES_DOMAIN` | object storage, used by signed upload and download links |

Only Caddy publishes ports (80 and 443). It obtains and renews TLS certificates from Let's Encrypt, adds HSTS and answers 404 to `/metrics` and `/internal/` paths. Data stores are reachable only inside the Compose network.

The Compose network is `172.30.0.0/24`. Caddy is `172.30.0.2` and the frontend `172.30.0.3`. The gateway trusts `X-Forwarded-For` from those two addresses only, and Caddy accepts it from the frontend only, so sign-in rate limits see the visitor's address. If that subnet collides with your host network, change it in `docker-compose.prod.yml`, `deploy/Caddyfile` and `TRUSTED_PROXY_CIDRS` together.

## 1. Prepare the server (once)

- Linux x86-64, at least 8 GB RAM, 4 vCPU and 40 GB disk.
- Docker Engine with Compose 2.24 or newer, plus `git`, `curl` and `openssl`.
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
| `BOOTSTRAP_ADMIN_EMAIL`, `BOOTSTRAP_ADMIN_PASSWORD` | the first administrator; remove the password after the first sign-in |
| `SMTP_*`, `MAIL_FROM` | needed for order mail and password recovery; empty turns them off |

Store a copy of `.env.production` somewhere safe and off the server. Without `MFA_ENCRYPTION_KEY` a restored database cannot verify anyone's second factor.

Every value is checked by the preflight, and again by each Go service at start-up because `APP_ENV=production`: placeholders, example and default passwords, secrets shorter than 32 characters, repetitive or reused values, non-public CORS origins and test switches are refused. Database passwords are placed inside URLs, so keep them to letters, digits and `. _ ~ -`.

Payments: no real payment provider is integrated, and the payment service refuses the simulators unless `APP_ENV` is `dev` or `staging`. In production they must stay off (`PAYMENT_SIMULATOR_ENABLED`, `LOCAL_PAYMENT_ENABLED`), so online payment does not work on this server.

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

A new installation has an empty catalogue. The demo seed commands refuse to run in production. Unless `MFA_REQUIRED=false`, staff set up a second factor at first sign-in.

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

## Changing secrets

- JWT refresh secret: move the old value to `JWT_REFRESH_SECRET_PREVIOUS`, set a new one, deploy.
- Database role and root passwords are applied only when a data volume is first created. Editing the env file later does not change them. Change the password inside the database first (`ALTER ROLE ... PASSWORD`, `db.changeUserPassword`), then edit the file and deploy.

## Known limits

- One server: a release restarts containers, so there are a few seconds of errors.
- Server-rendered catalogue pages call the gateway without the visitor's address, so their rate limit is shared.
- Health checks and `verify-deploy.sh` do not place an order. Walk through a purchase in a browser after the first release.
