# First server: backend on one VPS, storefront on Vercel

The backend and every data store run in containers on one server. The storefront and the backoffice portal (one Next.js application) run on Vercel. [deployment.md](deployment.md) is the reference for operations after the first release.

The `Deploy rehearsal` workflow runs these steps on a clean Ubuntu runner with `.test` hostnames and a local certificate authority.

## 1. Decide the names

Choose the Vercel project name first, because the backend only accepts browser calls from that exact host. The examples use `myshop.vercel.app` and `your-domain.com`.

| Setting | Example | Where it runs |
|---|---|---|
| `SHOP_DOMAIN` | `myshop.vercel.app` (or a custom domain attached to Vercel) | Vercel |
| `API_DOMAIN` | `api.your-domain.com` | VPS |
| `BACKOFFICE_DOMAIN` | `ops.your-domain.com` | VPS |
| `NOTIFY_DOMAIN` | `events.your-domain.com` | VPS |
| `FILES_DOMAIN` | `files.your-domain.com` | VPS |

You need a domain you control for the four VPS names.

## 2. Rent the server

- Ubuntu 24.04 LTS, x86-64, with a public IPv4 address.
- 4 vCPU, 8 GB RAM and 80 GB SSD. Images are built on the server, so do not go below this.
- In the provider firewall allow inbound 22, 80 and 443 (TCP) and 443 (UDP) only.

## 3. DNS

Create four `A` records pointing to the server address: `api`, `ops`, `events` and `files`. Wait until each one resolves:

```bash
getent ahostsv4 api.your-domain.com
```

Do not create an `AAAA` record unless the server answers on IPv6.

## 4. Prepare the server

Sign in as a user with `sudo`.

```bash
sudo apt-get update
sudo apt-get install -y git curl openssl python3 cron
curl -fsSL https://get.docker.com | sudo sh
sudo usermod -aG docker "$USER"
```

Sign out and in again, then check that `docker compose version` reports 2.24.4 or newer.

On a server with 8 GB, add swap so that an image build cannot run the machine out of memory:

```bash
sudo fallocate -l 4G /swapfile
sudo chmod 600 /swapfile
sudo mkswap /swapfile
sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
```

## 5. Get the code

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

Add the printed key under the repository's Settings, Deploy keys, without write access. Then clone with:

```bash
GIT_SSH_COMMAND='ssh -i ~/.ssh/commercelab_be' git clone git@github.com:hieuvu0611/commercelab-retail-be.git /opt/commercelab/be
git -C /opt/commercelab/be config core.sshCommand 'ssh -i ~/.ssh/commercelab_be'
```

## 6. Create `.env.production`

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

Edit it with `nano .env.production` and set these lines. Change existing lines, and add `LOCAL_PAYMENT_FAILURE_PERCENT`.

```
IMAGE_REGISTRY=commercelab
SHOP_DOMAIN=myshop.vercel.app
API_DOMAIN=api.your-domain.com
BACKOFFICE_DOMAIN=ops.your-domain.com
NOTIFY_DOMAIN=events.your-domain.com
FILES_DOMAIN=files.your-domain.com
ACME_EMAIL=you@your-domain.com
SERVER_IP=203.0.113.10
FRONTEND_HOSTING=external
S3_ACCESS_KEY=shopstorage
BOOTSTRAP_ADMIN_EMAIL=you@your-domain.com
BOOTSTRAP_ADMIN_PASSWORD=REPLACE_WITH_ADMIN_PASSWORD
ALLOW_SIMULATED_PAYMENTS=true
LOCAL_PAYMENT_ENABLED=true
LOCAL_PAYMENT_FAILURE_PERCENT=0
```

- Replace `REPLACE_WITH_ADMIN_PASSWORD` with your own password of at least 12 characters; preflight refuses the placeholder.
- The last three lines are for a server that takes no real money: orders are paid by a simulation. Without `LOCAL_PAYMENT_FAILURE_PERCENT=0`, 30 percent of the simulated payments fail.
- Leave `CADDY_CERTIFICATES=public`. Certificates then come from Let's Encrypt.
- Copy the finished file to a safe place off the server.

## 7. Deploy

```bash
scripts/deploy.sh v1 --build
```

The first build takes a long time. Run it inside `tmux` so that a lost SSH connection does not stop it. The command ends by listing every container and `Deployed v1`. If preflight fails, nothing was changed; fix the reported line and run it again.

Check from your own computer, in a clone of the repository:

```bash
scripts/verify-deploy.sh https://api.your-domain.com --backoffice https://ops.your-domain.com \
  --notification https://events.your-domain.com --files https://files.your-domain.com
```

## 8. Load demo data

A new installation has an empty catalogue.

```bash
scripts/load-demo-catalogue.sh
```

It loads about 30 products with prices and opening stock. It creates no account, and it refuses to run unless `ALLOW_SIMULATED_PAYMENTS=true`.

## 9. Deploy the storefront on Vercel

Import the `commercelab-retail-fe` repository as a Next.js project with the name you chose in step 1. Set these environment variables for Production:

| Variable | Value |
|---|---|
| `NEXT_PUBLIC_API_BASE_URL` | `https://api.your-domain.com/api/v1` |
| `NEXT_PUBLIC_BACKOFFICE_API_BASE_URL` | `https://ops.your-domain.com/api/v1` |
| `NEXT_PUBLIC_NOTIFICATION_API_BASE_URL` | `https://events.your-domain.com` |
| `NEXT_PUBLIC_MOCK_MODE` | `false` |
| `NEXTAUTH_URL` | `https://myshop.vercel.app` |
| `NEXTAUTH_SECRET` | a new value from `openssl rand -base64 32` |

`NEXT_PUBLIC_*` values are compiled into the build, so redeploy on Vercel after changing one. `TRUSTED_PROXY_HOPS` is not needed.

Preview deployments have other host names, which the backend refuses. Test on the production URL.

Check the storefront from your computer:

```bash
scripts/verify-deploy.sh https://api.your-domain.com --web https://myshop.vercel.app
```

## 10. First sign-in

Open `https://myshop.vercel.app/admin/login`, sign in with the bootstrap administrator and set up the second factor with an authenticator app. Keep the recovery codes. Then empty both `BOOTSTRAP_ADMIN_EMAIL` and `BOOTSTRAP_ADMIN_PASSWORD` in `.env.production`. The identity service refuses to start when only one of them is set, so the next release would fail.

Register a customer account in the shop and place one order.

## 11. Protect the server

```bash
scripts/backup.sh
scripts/restore-drill.sh /var/backups/commercelab/<timestamp>
```

Then add the cron jobs for backup, retention and alerts from [deployment.md](deployment.md), sections 7, 9 and 11.

## Releasing again

```bash
cd /opt/commercelab/be
git pull
scripts/deploy.sh "$(git rev-parse --short HEAD)" --build
```

Services are replaced one at a time while the old instances keep answering. To see which instance answers:

```bash
scripts/topology.py --project commercelab-prod --url https://api.your-domain.com
```

## Sign-in limits with a storefront on Vercel

Signing in, registering and password recovery go from Vercel's servers to the API, so the API sees Vercel's addresses instead of the visitor's.

- Registration is limited to `AUTH_REGISTER_LIMIT` (20) per address in 15 minutes, which visitors now share. Raise it in `.env.production` if sign-ups are refused.
- Sign-in is blocked for 15 minutes after 5 failures for one email from one address. Because addresses are shared, someone who knows an email can lock it out through the shop.
- Keep `AUTH_LOGIN_ADDRESS_LIMIT=0`. A limit per address would block every visitor at once.

A shop with real customers needs the storefront to send the visitor's address in a header that the gateway accepts only with a shared secret. Neither side does that yet. Do not add Vercel address ranges to `TRUSTED_PROXY_CIDRS`: other Vercel projects use the same addresses.

## Later: several servers

The files here run one server. Splitting across servers additionally needs:

- A registry: build once, push, and pull on every server (`deployment.md`, section 3, option B).
- Data stores on their own server, reachable only over the private network, with `DATABASE_URL_*`, `MONGO_URI`, `REDIS_ADDR`, broker, search, analytics and object storage addresses pointing there. The Compose files currently fix these names to containers on the same host.
- A load balancer in front of the application servers, with its address in `TRUSTED_PROXY_CIDRS`, and shared or balancer-terminated certificates.
- Backups and alerts run where the data is.

For EKS, `k8s-local-kind/` is a local lab, not a production manifest set.
