#!/usr/bin/env bash
set -euo pipefail

PROJECT="${1:-commercelab-stg-local}"

report() {
  local rows
  rows="$(docker exec "${PROJECT}-postgres-1" psql -v ON_ERROR_STOP=1 -U postgres -d commerce_lab -At -F ' ' -c "$2")"
  if [[ -n "${rows}" ]]; then
    echo "FAIL $1"
    echo "${rows}"
    failed=1
  else
    echo "OK   $1"
  fi
}

failed=0
report "payments match ledger" "WITH m AS (SELECT order_id, COALESCE(SUM(amount_vnd) FILTER (WHERE kind = 'COLLECTION'), 0) AS collected, COALESCE(SUM(amount_vnd) FILTER (WHERE kind = 'REFUND'), 0) AS refunded FROM ledger.payment_movements GROUP BY order_id) SELECT s.order_id, s.captured_amount, COALESCE(m.collected, 0), s.refunded_amount, COALESCE(m.refunded, 0) FROM payments.order_payment_summary s LEFT JOIN m USING (order_id) WHERE s.captured_amount <> COALESCE(m.collected, 0) OR s.refunded_amount <> COALESCE(m.refunded, 0)"
report "orders match payments" "SELECT o.order_id, o.captured_amount_vnd, s.captured_amount, o.refunded_amount_vnd, s.refunded_amount FROM orders.orders o JOIN payments.order_payment_summary s USING (order_id) WHERE o.captured_amount_vnd <> s.captured_amount OR o.refunded_amount_vnd <> s.refunded_amount"
report "journal is balanced" "SELECT entry_id FROM ledger.ledger_postings GROUP BY entry_id HAVING SUM(amount_vnd) FILTER (WHERE direction = 'DEBIT') IS DISTINCT FROM SUM(amount_vnd) FILTER (WHERE direction = 'CREDIT')"
report "stock is not negative" "SELECT sku_id, warehouse_id FROM inventory.stock_items WHERE on_hand - unsellable - reserved - committed < 0"
exit "${failed}"
