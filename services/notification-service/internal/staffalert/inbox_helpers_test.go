package staffalert

import (
	"context"

	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
)

func listed(d *domain.Dispatcher, recipientID string) []domain.NotificationItem {
	value, err := d.ListInbox(context.Background(), recipientID)
	if err != nil {
		panic(err)
	}
	return value
}
