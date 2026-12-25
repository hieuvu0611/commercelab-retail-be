-- +goose Up
ALTER TABLE support.exception_cases
    ADD COLUMN next_action TEXT NOT NULL DEFAULT '',
    ADD COLUMN unknowns TEXT NOT NULL DEFAULT '',
    ADD COLUMN closure_conditions TEXT NOT NULL DEFAULT '';

UPDATE support.exception_cases
SET closure_conditions = CASE category
    WHEN 'PAYMENT_UNKNOWN_EXPIRED' THEN 'The payment outcome is confirmed with the partner and the order and money match it'
    WHEN 'PICK_SHORTFALL' THEN 'The missing units are found or written off and the customer has an agreed remedy'
    WHEN 'TRANSFER_DISCREPANCY' THEN 'Both warehouses agree the received quantity and stock is adjusted with approval'
    WHEN 'SETTLEMENT_MISMATCH' THEN 'The difference is explained with evidence and, for a ledger discrepancy, approved in the ledger'
    WHEN 'RECEIVING_SHORTAGE' THEN 'The supplier delivers, credits or accepts the shortage in writing'
    WHEN 'CANCEL_ARBITRATION' THEN 'The parcel is stopped or delivered and any money owed is refunded'
    WHEN 'PAYMENT_AMOUNT_MISMATCH' THEN 'The collected amount is corrected or refunded and matches the order'
    WHEN 'DELIVERY_FAILED' THEN 'The parcel is delivered or returned and the order and money match the outcome'
    WHEN 'PARTIAL_DELIVERY' THEN 'Every unit is delivered, returned or refunded'
    WHEN 'STOCKTAKE_SHORTAGE' THEN 'The shortage is found or adjusted with approval and affected orders are settled'
    WHEN 'REFUND_STUCK' THEN 'The customer received the refund and the payment partner reference is recorded'
    ELSE ''
END
WHERE status <> 'RESOLVED_WITH_EVIDENCE';

-- +goose Down
ALTER TABLE support.exception_cases
    DROP COLUMN next_action,
    DROP COLUMN unknowns,
    DROP COLUMN closure_conditions;
