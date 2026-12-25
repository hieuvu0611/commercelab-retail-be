package casefeed

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/svcclient"
)

const casesPath = "/api/v1/backoffice/exception-cases"

type Case struct {
	CaseID      string `json:"caseId"`
	Category    string `json:"category"`
	ReferenceID string `json:"referenceId"`
	Summary     string `json:"summary"`
}

type OpenCase struct {
	CaseID       string `json:"caseId"`
	IsSLAOverdue bool   `json:"isSlaOverdue"`
}

type Backoffice struct {
	http    *svcclient.Client
	baseURL string
}

func NewBackoffice(baseURL string) *Backoffice {
	return &Backoffice{http: svcclient.New(svcclient.Config{}), baseURL: strings.TrimRight(baseURL, "/")}
}

func (b *Backoffice) send(ctx context.Context, c Case) error {
	_, err := b.http.Do(ctx, http.MethodPost, b.baseURL+casesPath, svcclient.Options{Internal: true}, c, nil)
	return err
}

func refused(err error) bool {
	var apiErr *svcclient.APIError
	return errors.As(err, &apiErr) && (apiErr.Status == http.StatusBadRequest || apiErr.Status == http.StatusUnprocessableEntity)
}

func (b *Backoffice) Post(ctx context.Context, c Case) error {
	err := b.send(ctx, c)
	if refused(err) {
		log.Printf("[notification-service] the backoffice refused case %s: %v", c.CaseID, err)
		return nil
	}
	return err
}

func (b *Backoffice) Unassigned(ctx context.Context) ([]OpenCase, error) {
	var open []OpenCase
	_, err := b.http.Do(ctx, http.MethodGet, b.baseURL+casesPath+"?status=OPEN_UNASSIGNED", svcclient.Options{Internal: true}, nil, &open)
	return open, err
}
