#!/usr/bin/env bash
set -eo pipefail

psql -v ON_ERROR_STOP=1 --username "${POSTGRES_USER}" --dbname "${POSTGRES_DB}" \
  -v iam_password="${IAM_DB_PASSWORD:-iam_secret}" \
  -v pricing_password="${PRICING_DB_PASSWORD:-pricing_secret}" \
  -v inventory_password="${INVENTORY_DB_PASSWORD:-inventory_secret}" \
  -v order_password="${ORDER_DB_PASSWORD:-order_secret}" \
  -v payment_password="${PAYMENT_DB_PASSWORD:-payment_secret}" \
  -v fulfillment_password="${FULFILLMENT_DB_PASSWORD:-fulfillment_secret}" \
  -v ledger_password="${LEDGER_DB_PASSWORD:-ledger_secret}" \
  -v support_password="${SUPPORT_DB_PASSWORD:-support_secret}" \
  -v notify_password="${NOTIFY_DB_PASSWORD:-notify_secret}" <<'SQL'
CREATE SCHEMA IF NOT EXISTS iam;
CREATE SCHEMA IF NOT EXISTS pricing;
CREATE SCHEMA IF NOT EXISTS inventory;
CREATE SCHEMA IF NOT EXISTS orders;
CREATE SCHEMA IF NOT EXISTS payments;
CREATE SCHEMA IF NOT EXISTS fulfillment;
CREATE SCHEMA IF NOT EXISTS ledger;
CREATE SCHEMA IF NOT EXISTS support;
CREATE SCHEMA IF NOT EXISTS notifications;

SELECT format('CREATE USER iam_svc_user WITH PASSWORD %L', :'iam_password')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'iam_svc_user') \gexec
SELECT format('CREATE USER pricing_svc_user WITH PASSWORD %L', :'pricing_password')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'pricing_svc_user') \gexec
SELECT format('CREATE USER inventory_svc_user WITH PASSWORD %L', :'inventory_password')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'inventory_svc_user') \gexec
SELECT format('CREATE USER order_svc_user WITH PASSWORD %L', :'order_password')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'order_svc_user') \gexec
SELECT format('CREATE USER payment_svc_user WITH PASSWORD %L', :'payment_password')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'payment_svc_user') \gexec
SELECT format('CREATE USER fulfillment_svc_user WITH PASSWORD %L', :'fulfillment_password')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'fulfillment_svc_user') \gexec
SELECT format('CREATE USER ledger_svc_user WITH PASSWORD %L', :'ledger_password')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'ledger_svc_user') \gexec
SELECT format('CREATE USER support_svc_user WITH PASSWORD %L', :'support_password')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'support_svc_user') \gexec
SELECT format('CREATE USER notify_svc_user WITH PASSWORD %L', :'notify_password')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'notify_svc_user') \gexec

ALTER ROLE iam_svc_user SET search_path TO iam;
ALTER ROLE pricing_svc_user SET search_path TO pricing;
ALTER ROLE inventory_svc_user SET search_path TO inventory;
ALTER ROLE order_svc_user SET search_path TO orders;
ALTER ROLE payment_svc_user SET search_path TO payments;
ALTER ROLE fulfillment_svc_user SET search_path TO fulfillment;
ALTER ROLE ledger_svc_user SET search_path TO ledger;
ALTER ROLE support_svc_user SET search_path TO support;
ALTER ROLE notify_svc_user SET search_path TO notifications;

GRANT USAGE, CREATE ON SCHEMA iam TO iam_svc_user;
GRANT USAGE, CREATE ON SCHEMA pricing TO pricing_svc_user;
GRANT USAGE, CREATE ON SCHEMA inventory TO inventory_svc_user;
GRANT USAGE, CREATE ON SCHEMA orders TO order_svc_user;
GRANT USAGE, CREATE ON SCHEMA payments TO payment_svc_user;
GRANT USAGE, CREATE ON SCHEMA fulfillment TO fulfillment_svc_user;
GRANT USAGE, CREATE ON SCHEMA ledger TO ledger_svc_user;
GRANT USAGE, CREATE ON SCHEMA support TO support_svc_user;
GRANT USAGE, CREATE ON SCHEMA notifications TO notify_svc_user;
SQL
