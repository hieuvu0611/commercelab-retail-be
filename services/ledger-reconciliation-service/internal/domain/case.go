package domain

import "time"

type CaseKind string

const (
	CaseAmountMismatch CaseKind = "AMOUNT_MISMATCH"
	CaseExtra          CaseKind = "EXTRA"
	CaseDuplicate      CaseKind = "DUPLICATE"
	CaseMissing        CaseKind = "MISSING"
)

// ReconciliationCase represents an open financial discrepancy requiring investigation (SC11)
type ReconciliationCase struct {
	CaseID            string     `json:"caseId"`
	BatchID           string     `json:"batchId"`
	LineNumber        int        `json:"lineNumber"`
	OrderID           string     `json:"orderId"`
	TransactionRef    string     `json:"transactionRef"`
	ExpectedPayoutVND int64      `json:"expectedPayoutVnd"`
	ActualPayoutVND   int64      `json:"actualPayoutVnd"`
	DiscrepancyVND    int64      `json:"discrepancyVnd"`
	CauseCategory     string     `json:"causeCategory"` // UNCLASSIFIED, FEE_ADJUSTMENT, BANK_CHARGE, GATEWAY_DISPUTE, OTHER
	Status            string     `json:"status"`        // OPEN, RESOLVED, ESCALATED, CLOSED
	AssignedTo        string     `json:"assignedTo"`
	ActionDueAt       *time.Time `json:"actionDueAt,omitempty"`
	ResolvedBy        string     `json:"resolvedBy"`
	ResolutionNotes   string     `json:"resolutionNotes"`
	ResolvedAt        *time.Time `json:"resolvedAt,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`

	Kind       CaseKind `json:"kind"`
	MovementID string   `json:"movementId"`

	ProposedBy          string     `json:"proposedBy"`
	ProposedAt          *time.Time `json:"proposedAt,omitempty"`
	EvidenceReference   string     `json:"evidenceReference"`
	CompensatingAccount string     `json:"compensatingAccount"`
	WriteOff            bool       `json:"writeOff"`
	RejectionNotes      string     `json:"rejectionNotes"`
}

type ProposeResolutionRequest struct {
	CauseCategory           string `json:"causeCategory"`
	ResolutionNotes         string `json:"resolutionNotes"`
	EvidenceReference       string `json:"evidenceReference"`
	CompensatingAccountCode string `json:"compensatingAccountCode"`
	WriteOff                bool   `json:"writeOff"`
}
