package approvalfeed

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/svcclient"
)

const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusRejected = "rejected"

	refundFeedPath     = "/api/v1/backoffice/approval-feed"
	adjustmentFeedPath = "/api/v1/inventory/internal/adjustments"

	supportLeadLimitVND = 500_000

	roleSupportLead  = "SUPPORT_LEAD"
	roleOpsMgr       = "OPS_MGR"
	roleFinanceMgr   = "FINANCE_MGR"
	roleWarehouseMgr = "WAREHOUSE_MGR"

	typeStockAdjustment = "STOCK_ADJUSTMENT"
)

var refundSubjects = map[string]string{
	"RETURN_REFUND":    "Return refund request",
	"EXCEPTION_REFUND": "Exceptional refund request",
}

type Request struct {
	ID         string
	Subject    string
	Type       string
	AmountVND  int64
	Status     string
	MakerID    string
	Approvers  []string
	PaymentDue bool
	ChangedAt  time.Time
}

type feed struct {
	http *svcclient.Client
	url  string
}

func newFeed(baseURL, path string) feed {
	return feed{http: svcclient.New(svcclient.Config{}), url: strings.TrimRight(baseURL, "/") + path}
}

func (f feed) read(ctx context.Context, out any) error {
	_, err := f.http.Do(ctx, http.MethodGet, f.url, svcclient.Options{Internal: true}, nil, out)
	return err
}

type Refunds struct{ feed feed }

func NewRefunds(backofficeURL string) *Refunds {
	return &Refunds{feed: newFeed(backofficeURL, refundFeedPath)}
}

func (r *Refunds) Requests(ctx context.Context) ([]Request, error) {
	var items []struct {
		ApprovalID  string    `json:"approvalId"`
		RequestType string    `json:"requestType"`
		AmountVND   int64     `json:"amountVnd"`
		Status      string    `json:"status"`
		MakerUserID string    `json:"makerUserId"`
		ChangedAt   time.Time `json:"changedAt"`
		CreatedAt   time.Time `json:"createdAt"`
	}
	if err := r.feed.read(ctx, &items); err != nil {
		return nil, err
	}
	var requests []Request
	for _, item := range items {
		subject, isRefund := refundSubjects[item.RequestType]
		if !isRefund {
			continue
		}
		request := Request{
			ID:        item.ApprovalID,
			Subject:   fmt.Sprintf("%s %s of %d VND", subject, item.ApprovalID, item.AmountVND),
			MakerID:   item.MakerUserID,
			Approvers: []string{roleOpsMgr, roleFinanceMgr},
			Type:      item.RequestType,
			AmountVND: item.AmountVND,
			ChangedAt: item.ChangedAt,
		}
		if item.AmountVND <= supportLeadLimitVND {
			request.Approvers = []string{roleSupportLead}
		}
		switch item.Status {
		case "PENDING":
			request.Status = StatusPending
		case "APPROVED":
			request.Status, request.PaymentDue = StatusApproved, true
		case "EXECUTED":
			request.Status, request.ChangedAt = StatusApproved, item.CreatedAt
		case "REJECTED":
			request.Status = StatusRejected
		default:
			continue
		}
		requests = append(requests, request)
	}
	return requests, nil
}

type Adjustments struct{ feed feed }

func NewAdjustments(inventoryURL string) *Adjustments {
	return &Adjustments{feed: newFeed(inventoryURL, adjustmentFeedPath)}
}

func (a *Adjustments) Requests(ctx context.Context) ([]Request, error) {
	var items []struct {
		AdjustmentID          string    `json:"adjustmentId"`
		Status                string    `json:"status"`
		MakerID               string    `json:"makerId"`
		RequiresJointApproval bool      `json:"requiresJointApproval"`
		FirstCheckerRole      string    `json:"firstCheckerRole"`
		ChangedAt             time.Time `json:"changedAt"`
	}
	if err := a.feed.read(ctx, &items); err != nil {
		return nil, err
	}
	var requests []Request
	for _, item := range items {
		request := Request{
			ID:        item.AdjustmentID,
			Subject:   "Stock adjustment " + item.AdjustmentID,
			MakerID:   item.MakerID,
			Approvers: []string{roleWarehouseMgr},
			Type:      typeStockAdjustment,
			ChangedAt: item.ChangedAt,
		}
		if item.RequiresJointApproval {
			request.Approvers = nil
			for _, role := range []string{roleOpsMgr, roleFinanceMgr} {
				if role != item.FirstCheckerRole {
					request.Approvers = append(request.Approvers, role)
				}
			}
		}
		switch item.Status {
		case "PENDING_APPROVAL":
			request.Status = StatusPending
		case "APPROVED":
			request.Status = StatusApproved
		case "REJECTED":
			request.Status = StatusRejected
		default:
			continue
		}
		requests = append(requests, request)
	}
	return requests, nil
}
