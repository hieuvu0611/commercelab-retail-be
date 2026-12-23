package staffalert

import (
	"context"
	"errors"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/casefeed"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
)

type fakeCases struct{ open []casefeed.OpenCase }

func (f *fakeCases) Unassigned(context.Context) ([]casefeed.OpenCase, error) { return f.open, nil }

type fakeStaff struct{ err error }

func (f fakeStaff) StaffByRole(_ context.Context, role string) ([]string, error) {
	return map[string][]string{"OPS_MGR": {"ops", "both"}, "SUPPORT_LEAD": {"lead", "both"}}[role], f.err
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
		items := inbox.ListInbox(holder)
		if len(items) != 1 || items[0].Category != "CASE" || items[0].Message != "Case CASE-1 needs an owner." {
			t.Fatalf("%s: %+v", holder, items)
		}
	}
	cases.open[0].IsSLAOverdue = true
	poll()
	poll()
	if items := inbox.ListInbox("ops"); len(items) != 2 || items[0].Message != "Case CASE-1 has had no owner for 30 minutes." {
		t.Fatalf("after the deadline: %+v", items)
	}
	cases.open = nil
	poll()
	if items := inbox.ListInbox("ops"); len(items) != 2 {
		t.Fatalf("resolved cases added %+v", items)
	}
}

func TestAFailedStaffLookupIsReported(t *testing.T) {
	alerter := New(&fakeCases{open: []casefeed.OpenCase{{CaseID: "CASE-1"}}}, fakeStaff{err: errors.New("down")}, domain.NewDispatcher())
	if err := alerter.Poll(context.Background()); err == nil {
		t.Fatal("expected the lookup error")
	}
}
