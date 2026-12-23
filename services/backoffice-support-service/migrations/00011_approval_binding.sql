-- +goose Up
UPDATE support.approval_requests a SET request_type = 'RETURN_REFUND'
WHERE a.request_type = 'EXCEPTION_REFUND' AND EXISTS (SELECT 1 FROM support.rma_requests r WHERE r.rma_id = a.reference_id);
UPDATE support.approval_requests a SET status = 'REJECTED', decision_note = 'superseded'
WHERE a.status IN ('PENDING', 'APPROVED') AND EXISTS (
    SELECT 1 FROM support.approval_requests b
    WHERE b.request_type = a.request_type AND b.reference_id = a.reference_id
      AND b.status IN ('PENDING', 'APPROVED') AND (b.created_at, b.approval_id) > (a.created_at, a.approval_id));
CREATE UNIQUE INDEX uq_approval_open ON support.approval_requests (request_type, reference_id)
WHERE status IN ('PENDING', 'APPROVED');
-- +goose Down
DROP INDEX support.uq_approval_open;
UPDATE support.approval_requests SET request_type = 'EXCEPTION_REFUND' WHERE request_type = 'RETURN_REFUND';
