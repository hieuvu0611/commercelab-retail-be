package domain

import (
	"context"
	"errors"
	"testing"
)

type brokenStore struct{ InboxStore }

func (brokenStore) InsertIdempotent(context.Context, NotificationItem) (NotificationItem, bool, error) {
	return NotificationItem{}, false, errors.New("database is down")
}

func TestDispatchReportsAStoreFailure(t *testing.T) {
	d := NewDispatcherWithStore(brokenStore{})
	if _, _, err := d.Dispatch(context.Background(), NotificationItem{EventID: "evt-1", RecipientID: "user-lan"}); err == nil {
		t.Fatal("a failed insert was reported as delivered")
	}
}

func TestTwoRecipientsOfOneEventBothGetItWithDifferentIDs(t *testing.T) {
	d := NewDispatcher()
	first, dup, err := d.Dispatch(context.Background(), NotificationItem{EventID: "evt-1", RecipientID: "a"})
	second, dup2, err2 := d.Dispatch(context.Background(), NotificationItem{EventID: "evt-1", RecipientID: "b"})
	if err != nil || err2 != nil || dup || dup2 || first.NotificationID == second.NotificationID || len(d.ListInbox("b")) != 1 {
		t.Fatalf("%+v %v / %+v %v", first, err, second, err2)
	}
}
