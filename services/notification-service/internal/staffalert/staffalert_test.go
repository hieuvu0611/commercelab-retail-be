package staffalert

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/approvalfeed"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/casefeed"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
)

type fakeCases struct{ open []casefeed.OpenCase }

func (f *fakeCases) Unassigned(context.Context) ([]casefeed.OpenCase, error) { return f.open, nil }

type fakeStaff struct{ err error }

func (f fakeStaff) StaffByRole(_ context.Context, role string) ([]string, error) {
	return map[string][]string{
		"OPS_MGR": {"ops", "both"}, "SUPPORT_LEAD": {"lead", "both"}, "FINANCE": {"cashier", "maker"}, "WAREHOUSE_MGR": {"maker", "keeper"},
	}[role], f.err
}

func TestHoldersHearOnceOfANewCaseAndOnceWhenItIsOverdue(t *testing.T) {
	ctx := context.Background()
	cases := &fakeCases{open: []casefeed.OpenCase{{CaseID: "CASE-1"}}}
	inbox := domain.NewDispatcher()
	alerter := New(cases, fakeStaff{}, inbox)
	poll := func() {
		if err := alerter.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}

	poll()
	poll()
	for _, holder := range []string{"ops", "lead", "both"} {
		items := listed(inbox, holder)
		if len(items) != 1 || items[0].Category != "CASE" || items[0].Message != "Case CASE-1 needs an owner." {
			t.Fatalf("%s: %+v", holder, items)
		}
	}
	cases.open[0].IsSLAOverdue = true
	poll()
	poll()
	if items := listed(inbox, "ops"); len(items) != 2 || items[0].Message != "Case CASE-1 has had no owner for 30 minutes." {
		t.Fatalf("after the deadline: %+v", items)
	}
	wantCase := []map[string]any{
		{"caseId": "CASE-1", "code": "CASE_NEEDS_OWNER"},
		{"caseId": "CASE-1", "code": "CASE_SLA_OVERDUE"},
	}
	for _, want := range wantCase {
		if !slices.ContainsFunc(listed(inbox, "ops"), func(item domain.NotificationItem) bool { return maps.Equal(item.Metadata, want) }) {
			t.Fatalf("no alert with metadata %v: %+v", want, listed(inbox, "ops"))
		}
	}
	cases.open = nil
	poll()
	if items := listed(inbox, "ops"); len(items) != 2 {
		t.Fatalf("resolved cases added %+v", items)
	}
}

func TestAFailedStaffLookupIsReported(t *testing.T) {
	alerter := New(&fakeCases{open: []casefeed.OpenCase{{CaseID: "CASE-1"}}}, fakeStaff{err: errors.New("down")}, domain.NewDispatcher())
	if err := alerter.Poll(context.Background()); err == nil {
		t.Fatal("expected the lookup error")
	}
}

type fakeRequests struct {
	list []approvalfeed.Request
	err  error
}

func (f *fakeRequests) Requests(context.Context) ([]approvalfeed.Request, error) {
	return f.list, f.err
}

func TestApproversHearOnceAndTheMakerHearsTheDecision(t *testing.T) {
	ctx := context.Background()
	since := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	source := &fakeRequests{list: []approvalfeed.Request{
		{ID: "ADJ-1", Type: "STOCK_ADJUSTMENT", Subject: "Stock adjustment ADJ-1", Status: approvalfeed.StatusPending, MakerID: "maker", Approvers: []string{"WAREHOUSE_MGR"}, ChangedAt: since.Add(time.Hour)},
		{ID: "OLD", Subject: "Stock adjustment OLD", Status: approvalfeed.StatusPending, MakerID: "maker", Approvers: []string{"OPS_MGR"}, ChangedAt: since.Add(-time.Hour)},
	}}
	inbox := domain.NewDispatcher()
	alerter := New(&fakeCases{}, fakeStaff{}, inbox).WithApprovals(since, source)
	poll := func() {
		if err := alerter.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	count := func(want map[string]int) {
		t.Helper()
		for holder, n := range want {
			if got := listed(inbox, holder); len(got) != n {
				t.Fatalf("%s has %d, want %d: %+v", holder, len(got), n, got)
			}
		}
	}

	poll()
	poll()
	count(map[string]int{"keeper": 1, "maker": 0, "ops": 0, "cashier": 0})
	if got := listed(inbox, "keeper")[0]; got.Category != "APPROVAL" || got.Message != "Stock adjustment ADJ-1 is waiting for your approval." {
		t.Fatalf("%+v", got)
	}

	want := map[string]any{"requestId": "ADJ-1", "code": "APPROVAL_PENDING", "subject": "STOCK_ADJUSTMENT"}
	if got := listed(inbox, "keeper")[0].Metadata; !maps.Equal(got, want) {
		t.Fatalf("metadata = %v", got)
	}

	source.list[0].Status = approvalfeed.StatusApproved
	source.list[0].PaymentDue = true
	poll()
	poll()
	count(map[string]int{"keeper": 1, "maker": 1, "cashier": 1})
	if got := listed(inbox, "maker")[0]; got.Message != "Stock adjustment ADJ-1 was approved." {
		t.Fatalf("%+v", got)
	}
}

func TestOneUnreachableSourceDoesNotSilenceTheOthers(t *testing.T) {
	inbox := domain.NewDispatcher()
	down := &fakeRequests{err: errors.New("inventory down")}
	up := &fakeRequests{list: []approvalfeed.Request{
		{ID: "APP-1", Subject: "Refund request APP-1", Status: approvalfeed.StatusPending, MakerID: "m", Approvers: []string{"SUPPORT_LEAD"}, ChangedAt: time.Now()},
	}}
	alerter := New(&fakeCases{}, fakeStaff{}, inbox).WithApprovals(time.Time{}, down, up)

	if err := alerter.Poll(context.Background()); err == nil {
		t.Fatal("expected the failure to be reported")
	}
	if got := listed(inbox, "lead"); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}
