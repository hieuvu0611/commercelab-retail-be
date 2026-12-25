.PHONY: seed seed-accounts migrate dlq test-integration infra-up infra-down benchmark-up benchmark-down benchmark-stats build test run-gateway run-iam run-catalog run-inventory run-order run-payment run-fulfillment run-ledger run-notification run-backoffice

infra-up:
	docker compose up -d

infra-down:
	docker compose down

# Chạy toàn bộ 14 containers (4 Infra + 10 Microservices) với trần cứng <= 250MB RAM & <= 0.25 CPU/service
benchmark-up:
	docker compose --profile app up -d --build

benchmark-down:
	docker compose --profile app down

# Đo lường trực tiếp CPU / RAM thực tế so với trần 250MB / 0.25 CPU
benchmark-stats:
	docker stats --format "table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}\t{{.NetIO}}"

GO_ENV = PATH="$$(GOTOOLCHAIN=local go env GOROOT)/bin:$$PATH" GOTOOLCHAIN=local

build:
	$(GO_ENV) go build ./...

# Apply the versioned SQL migrations of every service (or `make migrate SERVICE=iam`) to Postgres.
migrate:
	$(GO_ENV) go run ./cmd/migrate $(SERVICE)

test:
	$(GO_ENV) go test -v -race ./...

dlq:
	$(GO_ENV) go run ./cmd/dlq $(ARGS)

# Load the demo catalog (categories, ~30 products with variants, prices, placeholder images) and its opening stock
# (mixed in stock / low / out) into the inventory schema. Idempotent.
# Needs the migrated Postgres and MongoDB (see DATABASE_URL_PRICING, MONGO_URI, MONGO_DATABASE).
seed: seed-accounts
	$(GO_ENV) go run ./services/catalog-pricing-service/cmd/seed
	$(GO_ENV) go run ./services/catalog-pricing-service/cmd/seed-stock
	APP_ENV=$${APP_ENV:-dev} $(GO_ENV) go run ./services/order-checkout-service/cmd/seed-demo

seed-accounts:
	APP_ENV=$${APP_ENV:-dev} DEV_SEED_PASSWORD=$${DEV_SEED_PASSWORD:-Dev-Passw0rd-2026} $(GO_ENV) go run ./services/iam-auth-service/cmd/seed-demo

# Run the integration tests against disposable Postgres, Mongo and Redis (own Compose project, always cleaned up).
test-integration:
	./scripts/test-integration.sh

run-gateway:
	go run ./services/api-gateway/cmd/main.go

run-iam:
	go run ./services/iam-auth-service/cmd/main.go

run-catalog:
	go run ./services/catalog-pricing-service/cmd/main.go

run-inventory:
	go run ./services/inventory-warehouse-service/cmd/main.go

run-order:
	go run ./services/order-checkout-service/cmd/main.go

run-payment:
	go run ./services/payment-service/cmd/main.go

run-fulfillment:
	go run ./services/fulfillment-shipping-service/cmd/main.go

run-ledger:
	go run ./services/ledger-reconciliation-service/cmd/main.go

run-notification:
	go run ./services/notification-service/cmd/main.go

run-backoffice:
	cd services/backoffice-support-service && pnpm start:dev
