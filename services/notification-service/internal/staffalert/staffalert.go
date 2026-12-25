package staffalert

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/approvalfeed"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/casefeed"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
)

const (
	categoryCase     = "CASE"
	categoryApproval = "APPROVAL"
	roleFinance      = "FINANCE"
	eventDigestBytes = 16
)

var alertedRoles = []string{"OPS_MGR", "SUPPORT_LEAD"}

type Cases interface {
	Unassigned(ctx context.Context) ([]casefeed.OpenCase, error)
}

type Staff interface {
	StaffByRole(ctx context.Context, role string) ([]string, error)
}

type Inbox interface {
	Dispatch(ctx context.Context, n domain.NotificationItem) (domain.NotificationItem, bool, error)
}

type Approvals interface {
	Requests(ctx context.Context) ([]approvalfeed.Request, error)
}

type Alerter struct {
	cases     Cases
	staff     Staff
	inbox     Inbox
	since     time.Time
	approvals []Approvals
}

func New(cases Cases, staff Staff, inbox Inbox) *Alerter {
	return &Alerter{cases: cases, staff: staff, inbox: inbox}
}

func (a *Alerter) WithApprovals(since time.Time, sources ...Approvals) *Alerter {
	a.since, a.approvals = since, sources
	return a
}

func (a *Alerter) Poll(ctx context.Context) error {
	failures := []error{a.pollCases(ctx)}
	for _, source := range a.approvals {
		failures = append(failures, a.pollApprovals(ctx, source))
	}
	return errors.Join(failures...)
}

func (a *Alerter) pollCases(ctx context.Context) error {
	open, err := a.cases.Unassigned(ctx)
	if err != nil || len(open) == 0 {
		return err
	}
	holders, err := a.holders(ctx, alertedRoles)
	if err != nil {
		return err
	}
	for _, c := range open {
		if err := a.tell(ctx, holders, c.CaseID, "case-new", "CASE_NEEDS_OWNER", "New case", "Case "+c.CaseID+" needs an owner."); err != nil {
			return err
		}
		if !c.IsSLAOverdue {
			continue
		}
		if err := a.tell(ctx, holders, c.CaseID, "case-sla", "CASE_SLA_OVERDUE", "Case still unassigned", "Case "+c.CaseID+" has had no owner for 30 minutes."); err != nil {
			return err
		}
	}
	return nil
}

func (a *Alerter) pollApprovals(ctx context.Context, source Approvals) error {
	requests, err := source.Requests(ctx)
	if err != nil {
		return err
	}
	for _, request := range requests {
		if request.ChangedAt.Before(a.since) {
			continue
		}
		if err := a.tellApproval(ctx, request); err != nil {
			return err
		}
	}
	return nil
}

func (a *Alerter) tellApproval(ctx context.Context, request approvalfeed.Request) error {
	var recipients []string
	var err error
	title, body := "Approval needed", request.Subject+" is waiting for your approval."
	switch request.Status {
	case approvalfeed.StatusPending:
		recipients, err = a.holders(ctx, request.Approvers)
		recipients = slices.DeleteFunc(recipients, func(id string) bool { return id == request.MakerID })
	default:
		title, body = "Request "+request.Status, request.Subject+" was "+request.Status+"."
		if request.PaymentDue {
			recipients, err = a.holders(ctx, []string{roleFinance})
		}
		if !slices.Contains(recipients, request.MakerID) {
			recipients = append(recipients, request.MakerID)
		}
	}
	if err != nil {
		return err
	}
	metadata := map[string]any{"requestId": request.ID, "code": "APPROVAL_" + strings.ToUpper(request.Status), "subject": request.Type}
	if request.AmountVND > 0 {
		metadata["amountVnd"] = request.AmountVND
	}
	for _, recipient := range recipients {
		if err := a.dispatch(ctx, recipient, "approval-"+request.Status, request.ID, categoryApproval, title, body, metadata); err != nil {
			return err
		}
	}
	return nil
}

func (a *Alerter) holders(ctx context.Context, roles []string) ([]string, error) {
	var holders []string
	for _, role := range roles {
		ids, err := a.staff.StaffByRole(ctx, role)
		if err != nil {
			return nil, err
		}
		holders = append(holders, ids...)
	}
	slices.Sort(holders)
	return slices.Compact(holders), nil
}

func (a *Alerter) tell(ctx context.Context, holders []string, caseID, kind, code, title, body string) error {
	for _, holder := range holders {
		if err := a.dispatch(ctx, holder, kind, caseID, categoryCase, title, body, map[string]any{"caseId": caseID, "code": code}); err != nil {
			return err
		}
	}
	return nil
}

func (a *Alerter) dispatch(ctx context.Context, recipient, kind, subjectID, category, title, body string, metadata map[string]any) error {
	digest := sha256.Sum256([]byte(subjectID))
	_, _, err := a.inbox.Dispatch(ctx, domain.NotificationItem{
		EventID: kind + "-" + hex.EncodeToString(digest[:eventDigestBytes]), RecipientID: recipient,
		Category: category, Title: title, Message: body, Metadata: metadata,
	})
	return err
}

func (a *Alerter) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := a.Poll(ctx); err != nil {
				log.Printf("[notification-service] staff alert poll failed: %v", err)
			}
		}
	}
}
