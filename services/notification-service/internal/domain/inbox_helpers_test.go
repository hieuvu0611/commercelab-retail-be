package domain

import (
	"context"
)

func listed(d *Dispatcher, recipientID string) []NotificationItem {
	value, err := d.ListInbox(context.Background(), recipientID)
	if err != nil {
		panic(err)
	}
	return value
}

func markedAll(d *Dispatcher, recipientID string) int {
	value, err := d.MarkAllAsRead(context.Background(), recipientID)
	if err != nil {
		panic(err)
	}
	return value
}

func markedRead(d *Dispatcher, recipientID, notificationID string) bool {
	value, err := d.MarkAsRead(context.Background(), recipientID, notificationID)
	if err != nil {
		panic(err)
	}
	return value
}

func unreadOf(d *Dispatcher, recipientID string) int {
	value, err := d.UnreadCount(context.Background(), recipientID)
	if err != nil {
		panic(err)
	}
	return value
}
