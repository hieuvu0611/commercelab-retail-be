//go:build integration

package ordermail

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/mail"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/peers"
)

type contacts map[string]string

func (c contacts) Email(_ context.Context, userID string) (string, error) {
	address, ok := c[userID]
	if !ok {
		return "", peers.ErrNotFound
	}
	return address, nil
}

type server struct {
	down bool
	sent []mail.Message
}

func (s *server) Send(_ context.Context, m mail.Message) error {
	if s.down {
		return errors.New("mail server is down")
	}
	s.sent = append(s.sent, m)
	return nil
}

func TestQueuedMailIsSentOnceAfterTheServerReturnsAndNeverToDeletedAccounts(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL_NOTIFICATIONS")
	if dsn == "" {
		t.Skip("DATABASE_URL_NOTIFICATION is not set; run `make test-integration`")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	pool, err := db.ConnectPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DELETE FROM notifications.email_deliveries`); err != nil {
		t.Fatal(err)
	}
	run := fmt.Sprint(time.Now().UnixNano())
	buyer, gone, erased := "buyer-"+run, "gone-"+run, "erased-"+run
	smtp := &server{down: true}
	queue := New(pool, contacts{buyer: "buyer@example.com", erased: "erased@example.com"}, smtp)
	for _, user := range []string{buyer, gone, erased} {
		for range 2 {
			if err := queue.Enqueue(ctx, "evt-"+run, user, "Order confirmed", "Order O-1 is confirmed."); err != nil {
				t.Fatal(err)
			}
		}
	}
	store := domain.NewPostgresStore(pool)
	if err := store.EraseUser(ctx, erased, time.Now(), time.Now().AddDate(1, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := queue.Enqueue(ctx, "evt-late-"+run, erased, "Order confirmed", "again"); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	if err := queue.DeliverDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(smtp.sent) != 0 {
		t.Fatalf("sent while down: %+v", smtp.sent)
	}
	smtp.down = false
	for _, later := range []time.Duration{2 * time.Minute, time.Hour, 24 * time.Hour} {
		if err := queue.DeliverDue(ctx, now.Add(later)); err != nil {
			t.Fatal(err)
		}
	}
	if len(smtp.sent) != 1 || smtp.sent[0].To != "buyer@example.com" {
		t.Fatalf("sent: %+v", smtp.sent)
	}
}
