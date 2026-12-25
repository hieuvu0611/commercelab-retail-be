package domain

import (
	"errors"
	"time"
)

var (
	ErrReplenishmentNotFound        = errors.New("replenishment request not found")
	ErrReplenishmentState           = errors.New("invalid replenishment request state transition")
	ErrReplenishmentSelfDecision    = errors.New("maker-checker violation: the requester cannot decide their own replenishment request (P10)")
	ErrReplenishmentAlreadyOpen     = errors.New("an open replenishment request already exists for this SKU and warehouse")
	ErrReplenishmentCancelForbidden = errors.New("only the requester or an approver can cancel a replenishment request")
	ErrStockRecordNotFound          = errors.New("no stock record for this SKU in this warehouse")
)

const (
	ReplenishmentPending   = "PENDING"
	ReplenishmentApproved  = "APPROVED"
	ReplenishmentRejected  = "REJECTED"
	ReplenishmentOrdered   = "ORDERED"
	ReplenishmentCancelled = "CANCELLED"
)

const CancellationSuperseded = "SUPERSEDED_AFTER_PO_REJECTION"

const (
	MaxReplenishmentQuantity int64 = 1_000_000
	MaxReorderLevel          int64 = 1_000_000
	MaxUnitCostVND           int64 = 1_000_000_000
)

type LowStockItem struct {
	SkuID             string `json:"skuId"`
	WarehouseID       string `json:"warehouseId"`
	Available         int64  `json:"available"`
	ReorderLevel      int64  `json:"reorderLevel"`
	CustomLevel       bool   `json:"customLevel"`
	OpenRequestID     string `json:"openRequestId,omitempty"`
	OpenRequestStatus string `json:"openRequestStatus,omitempty"`
}

type ReplenishmentRequest struct {
	RequestID          string     `json:"requestId"`
	WarehouseID        string     `json:"warehouseId"`
	SkuID              string     `json:"skuId"`
	Quantity           int64      `json:"quantity"`
	Reason             string     `json:"reason"`
	Status             string     `json:"status"`
	RequestedBy        string     `json:"requestedBy"`
	DecidedBy          string     `json:"decidedBy,omitempty"`
	DecidedAt          *time.Time `json:"decidedAt,omitempty"`
	DecisionNote       string     `json:"decisionNote,omitempty"`
	POID               string     `json:"poId,omitempty"`
	CancelledBy        string     `json:"cancelledBy,omitempty"`
	CancelledAt        *time.Time `json:"cancelledAt,omitempty"`
	CancellationReason string     `json:"cancellationReason,omitempty"`
	CancellationCode   string     `json:"cancellationCode,omitempty"`
	CreatedAt          time.Time  `json:"createdAt"`
	UpdatedAt          time.Time  `json:"updatedAt"`
}

type ReplenishmentOrder struct {
	SupplierID  string
	UnitCostVND int64
	Notes       string
	CreatedBy   string
}

func IsOpenReplenishment(status string) bool {
	return status == ReplenishmentPending || status == ReplenishmentApproved
}

func CanDecideReplenishment(request ReplenishmentRequest, deciderID string) error {
	if deciderID == "" {
		return errors.New("approver ID is required")
	}
	if request.RequestedBy == deciderID {
		return ErrReplenishmentSelfDecision
	}
	if request.Status != ReplenishmentPending {
		return ErrReplenishmentState
	}
	return nil
}

func CanCancelReplenishment(request ReplenishmentRequest, actorID string, isApprover bool) error {
	if actorID == "" || (!isApprover && request.RequestedBy != actorID) {
		return ErrReplenishmentCancelForbidden
	}
	if !IsOpenReplenishment(request.Status) {
		return ErrReplenishmentState
	}
	return nil
}
