package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/repository"
)

type caseDesk struct {
	t    *testing.T
	repo *repository.LedgerRepository
	srv  http.Handler
}

var (
	maker   = auth.Identity{UserID: "fin-01", Roles: []string{"FINANCE"}, WarehouseScopes: []string{"ALL"}}
	manager = auth.Identity{UserID: "mgr-01", Roles: []string{"FINANCE_MGR"}, WarehouseScopes: []string{"ALL"}}
	checker = auth.Identity{UserID: "ops-01", Roles: []string{"OPS_MGR"}, WarehouseScopes: []string{"ALL"}}
)

const proposalBody = `{"causeCategory":"FEE_ADJUSTMENT","resolutionNotes":"card surcharge","evidenceReference":"MAIL-7","compensatingAccountCode":"6410"}`

func newCaseDesk(t *testing.T) caseDesk {
	t.Helper()
	authtest.Configure(t)
	repo := repository.NewLedgerRepository(nil)
	return caseDesk{t: t, repo: repo, srv: NewServer(repo, repository.NewSettlementRepository(nil), repository.NewCaseRepository(nil), nil, false)}
}

func (d caseDesk) reconcile(rows string) string {
	d.t.Helper()
	body, _ := json.Marshal(map[string]string{"content": "transaction_ref,order_id,type,gross_amount_vnd,fee_amount_vnd,net_amount_vnd,transacted_at\n" + rows})
	rec := call(d.t, d.srv, http.MethodPost, "/api/v1/admin/ledger/settlements/import", string(body), &maker)
	if rec.Code != http.StatusCreated {
		d.t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	var imported struct {
		Data struct {
			Batch struct {
				BatchID string `json:"batchId"`
			} `json:"batch"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &imported); err != nil {
		d.t.Fatal(err)
	}
	batchID := imported.Data.Batch.BatchID
	if rec := call(d.t, d.srv, http.MethodPost, "/api/v1/admin/ledger/settlements/batches/"+batchID+"/match", "", &maker); rec.Code != http.StatusOK {
		d.t.Fatalf("match: %d %s", rec.Code, rec.Body)
	}
	return batchID
}

func (d caseDesk) find(kind domain.CaseKind) domain.ReconciliationCase {
	d.t.Helper()
	rec := call(d.t, d.srv, http.MethodGet, "/api/v1/admin/ledger/discrepancies", "", &maker)
	var listed struct {
		Data []domain.ReconciliationCase `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		d.t.Fatal(err)
	}
	for _, c := range listed.Data {
		if c.Kind == kind {
			return c
		}
	}
	d.t.Fatalf("no %s case in %+v", kind, listed.Data)
	return domain.ReconciliationCase{}
}

func (d caseDesk) act(caseID, action, body string, who *auth.Identity, status int, code string) {
	d.t.Helper()
	rec := call(d.t, d.srv, http.MethodPost, "/api/v1/admin/ledger/discrepancies/"+caseID+"/"+action, body, who)
	var failed struct {
		Code string `json:"code"`
	}
	if code != "" {
		if err := json.Unmarshal(rec.Body.Bytes(), &failed); err != nil {
			d.t.Fatal(err)
		}
	}
	if rec.Code != status || failed.Code != code {
		d.t.Fatalf("%s by %s = %d %s", action, who.UserID, rec.Code, rec.Body)
	}
}

func (d caseDesk) balance(code string) int64 {
	d.t.Helper()
	account, err := d.repo.GetAccount(d.t.Context(), code)
	if err != nil {
		d.t.Fatal(err)
	}
	return account.BalanceVND
}

func (d caseDesk) entries() int {
	d.t.Helper()
	_, total, err := d.repo.ListJournalEntries(d.t.Context(), "", 100, 0)
	if err != nil {
		d.t.Fatal(err)
	}
	return total
}

func TestTwoPeopleCloseTheShortPayout(t *testing.T) {
	d := newCaseDesk(t)
	recordCollection(t, d.repo, "O-SC11", 660000)
	d.reconcile("TX-SC11,O-SC11,COLLECTION,660000,6600,650000,2026-11-16")
	c := d.find(domain.CaseAmountMismatch)
	if c.DiscrepancyVND != 3400 || c.Status != "OPEN" || d.balance("1388") != 3400 {
		t.Fatalf("case = %+v", c)
	}

	for _, body := range []string{
		`{"resolutionNotes":"n","evidenceReference":"e"}`,
		`{"causeCategory":"OTHER","evidenceReference":"e"}`,
		`{"causeCategory":"OTHER","resolutionNotes":"n"}`,
		`{"causeCategory":"OTHER","resolutionNotes":"n","evidenceReference":"e","writeOff":true}`,
		`{"causeCategory":"OTHER","resolutionNotes":"n","evidenceReference":"e","compensatingAccountCode":"5110"}`,
	} {
		d.act(c.CaseID, "propose", body, &maker, 400, "VALIDATION_FAILED")
	}
	before := d.entries()
	d.act(c.CaseID, "approve", "", &checker, 409, "INVALID_CASE_STATE")
	d.act(c.CaseID, "propose", proposalBody, &manager, 200, "")
	d.act(c.CaseID, "approve", "", &manager, 403, "SELF_APPROVAL")
	d.act(c.CaseID, "approve", "", &maker, 403, "FORBIDDEN")
	d.act(c.CaseID, "reject", `{"notes":""}`, &checker, 400, "VALIDATION_FAILED")
	d.act(c.CaseID, "reject", `{"notes":"attach the contract"}`, &checker, 200, "")
	if got := d.find(domain.CaseAmountMismatch); got.Status != "OPEN" || got.RejectionNotes != "attach the contract" || d.entries() != before {
		t.Fatalf("after reject = %+v", got)
	}
	d.act(c.CaseID, "propose", proposalBody, &maker, 200, "")
	d.act(c.CaseID, "approve", "", &checker, 200, "")
	got := d.find(domain.CaseAmountMismatch)
	if got.Status != "RESOLVED" || got.ProposedBy != "fin-01" || got.ResolvedBy != "ops-01" || d.entries() != before+1 || d.balance("1388") != 0 || d.balance("5110") != 660000 {
		t.Fatalf("after approval = %+v", got)
	}
	d.act(c.CaseID, "approve", "", &checker, 409, "INVALID_CASE_STATE")
	d.act("case-nope", "approve", "", &checker, 404, "NOT_FOUND")
	d.act(c.CaseID, "resolve", proposalBody, &checker, 404, "")
}

func TestAMissingCaseIsWrittenOffByTwoPeopleOrNotAtAll(t *testing.T) {
	d := newCaseDesk(t)
	recordCollection(t, d.repo, "O-PRESENT", 100000)
	recordCollection(t, d.repo, "O-LOST", 200000)
	recordCollection(t, d.repo, "O-LATE", 300000)
	d.reconcile("TX-1,O-PRESENT,COLLECTION,100000,1000,99000,2026-11-16")
	lost, late := "case_missing_evt-O-LOST", "case_missing_evt-O-LATE"
	writeOff := `{"causeCategory":"GATEWAY_DISPUTE","resolutionNotes":"never paid","evidenceReference":"TICKET-3","writeOff":true}`

	d.act(lost, "propose", proposalBody, &maker, 400, "VALIDATION_FAILED")
	d.act(lost, "propose", writeOff, &maker, 200, "")
	d.act(late, "propose", writeOff, &maker, 200, "")
	before := d.entries()
	d.act(lost, "approve", "", &checker, 200, "")
	movement, _ := d.repo.Movement("evt-O-LOST")
	if movement.WrittenOffCaseID != lost || d.entries() != before+1 {
		t.Fatalf("written off movement = %+v", movement)
	}

	d.reconcile("TX-2,O-LATE,COLLECTION,300000,3000,297000,2026-11-16")
	before = d.entries()
	d.act(late, "approve", "", &checker, 409, "INVALID_CASE_STATE")
	if d.entries() != before {
		t.Fatal("a settled record was written off")
	}
}
