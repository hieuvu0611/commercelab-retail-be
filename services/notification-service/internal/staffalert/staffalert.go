package staffalert

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"slices"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/casefeed"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
)

const (
	categoryCase     = "CASE"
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

type Alerter struct {
	cases Cases
	staff Staff
	inbox Inbox
}

func New(cases Cases, staff Staff, inbox Inbox) *Alerter {
	return &Alerter{cases: cases, staff: staff, inbox: inbox}
}

func (a *Alerter) Poll(ctx context.Context) error {
	open, err := a.cases.Unassigned(ctx)
	if err != nil || len(open) == 0 {
		return err
	}
	var holders []string
	for _, role := range alertedRoles {
		ids, err := a.staff.StaffByRole(ctx, role)
		if err != nil {
			return err
		}
		holders = append(holders, ids...)
	}
	slices.Sort(holders)
	holders = slices.Compact(holders)
	for _, c := range open {
		if err := a.tell(ctx, holders, c.CaseID, "case-new", "New case", "Case "+c.CaseID+" needs an owner."); err != nil {
			return err
		}
		if !c.IsSLAOverdue {
			continue
		}
		if err := a.tell(ctx, holders, c.CaseID, "case-sla", "Case still unassigned", "Case "+c.CaseID+" has had no owner for 30 minutes."); err != nil {
			return err
		}
	}
	return nil
}

func (a *Alerter) tell(ctx context.Context, holders []string, caseID, kind, title, body string) error {
	digest := sha256.Sum256([]byte(caseID))
	for _, holder := range holders {
		_, _, err := a.inbox.Dispatch(ctx, domain.NotificationItem{
			EventID: kind + "-" + hex.EncodeToString(digest[:eventDigestBytes]), RecipientID: holder,
			Category: categoryCase, Title: title, Message: body, Metadata: map[string]any{"caseId": caseID},
		})
		if err != nil {
			return err
		}
	}
	return nil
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
