package peers

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/svcclient"
)

var ErrNotFound = errors.New("not found by the owning service")

type Owner struct {
	UserID        string `json:"userId"`
	PaymentMethod string `json:"paymentMethod"`
	Channel       string `json:"channel"`
}

type Client struct {
	http             *svcclient.Client
	orderURL, iamURL string
}

func New(orderURL, iamURL string) *Client {
	return &Client{http: svcclient.New(svcclient.Config{}), orderURL: strings.TrimRight(orderURL, "/"), iamURL: strings.TrimRight(iamURL, "/")}
}

func (c *Client) get(ctx context.Context, target string, out any) error {
	_, err := c.http.Do(ctx, http.MethodGet, target, svcclient.Options{Internal: true}, nil, out)
	var apiErr *svcclient.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return ErrNotFound
	}
	return err
}

func (c *Client) Owner(ctx context.Context, orderID string) (Owner, error) {
	var owner Owner
	err := c.get(ctx, c.orderURL+"/api/v1/orders/internal/"+url.PathEscape(orderID)+"/owner", &owner)
	return owner, err
}

func (c *Client) Email(ctx context.Context, userID string) (string, error) {
	var contact struct {
		Email string `json:"email"`
	}
	err := c.get(ctx, c.iamURL+"/api/v1/users/internal/email/"+url.PathEscape(userID), &contact)
	return contact.Email, err
}

func (c *Client) StaffByRole(ctx context.Context, role string) ([]string, error) {
	var ids []string
	err := c.get(ctx, c.iamURL+"/api/v1/users/internal/by-role/"+url.PathEscape(role), &ids)
	return ids, err
}
