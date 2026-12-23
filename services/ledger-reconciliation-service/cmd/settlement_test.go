package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/repository"
)

func TestSettlementImportAPI(t *testing.T) {
	authtest.Configure(t)
	repo := repository.NewLedgerRepository(nil)
	settleRepo := repository.NewSettlementRepository(nil)
	srv := NewServer(repo, settleRepo, nil, nil, false)

	recordCollection(t, repo, "O-660K", 660000)
	recordCollection(t, repo, "O-100K", 100000)

	financeStaff := auth.Identity{UserID: "fin-01", Roles: []string{"FINANCE"}, WarehouseScopes: []string{"ALL"}}

	csvPayload := `transaction_ref,order_id,type,gross_amount_vnd,fee_amount_vnd,net_amount_vnd,transacted_at
TX-VNPAY-001,O-660K,COLLECTION,660000,6600,650000,2026-11-16T15:30:00+07:00
TX-VNPAY-002,O-100K,COLLECTION,100000,1000,99000,2026-11-16T16:00:00+07:00`

	var firstBatchID string

	t.Run("first import succeeds with 201 Created and alreadyImported=false", func(t *testing.T) {
		body := map[string]string{
			"filename": "settlement-20261116.csv",
			"s3Key":    "s3://bucket/settlements/20261116.csv",
			"content":  csvPayload,
		}
		bytes, _ := json.Marshal(body)

		rec := call(t, srv, http.MethodPost, "/api/v1/admin/ledger/settlements/import", string(bytes), &financeStaff)
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected 201 Created, got %d (%s)", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data struct {
				AlreadyImported bool `json:"alreadyImported"`
				LinesCount      int  `json:"linesCount"`
				Batch           struct {
					BatchID       string `json:"batchId"`
					TotalGrossVND int64  `json:"totalGrossVnd"`
					TotalNetVND   int64  `json:"totalNetVnd"`
				} `json:"batch"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if resp.Data.AlreadyImported {
			t.Fatal("expected alreadyImported to be false on first import")
		}
		if resp.Data.LinesCount != 2 {
			t.Fatalf("expected 2 lines, got %d", resp.Data.LinesCount)
		}
		if resp.Data.Batch.TotalGrossVND != 760_000 {
			t.Fatalf("expected 760,000 gross, got %d", resp.Data.Batch.TotalGrossVND)
		}
		firstBatchID = resp.Data.Batch.BatchID
	})

	t.Run("re-importing same CSV is strictly idempotent (200 OK and alreadyImported=true)", func(t *testing.T) {
		body := map[string]string{
			"filename": "settlement-20261116.csv",
			"s3Key":    "s3://bucket/settlements/20261116.csv",
			"content":  csvPayload,
		}
		bytes, _ := json.Marshal(body)

		rec := call(t, srv, http.MethodPost, "/api/v1/admin/ledger/settlements/import", string(bytes), &financeStaff)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for idempotent duplicate, got %d (%s)", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data struct {
				AlreadyImported bool `json:"alreadyImported"`
				Batch           struct {
					BatchID string `json:"batchId"`
				} `json:"batch"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if !resp.Data.AlreadyImported {
			t.Fatal("expected alreadyImported to be true on second import")
		}
		if resp.Data.Batch.BatchID != firstBatchID {
			t.Fatalf("expected same batch ID %s, got %s", firstBatchID, resp.Data.Batch.BatchID)
		}
	})

	t.Run("list batches returns imported batch", func(t *testing.T) {
		rec := call(t, srv, http.MethodGet, "/api/v1/admin/ledger/settlements/batches", "", &financeStaff)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		var resp struct {
			Data struct {
				Total   int `json:"total"`
				Batches []struct {
					BatchID string `json:"batchId"`
				} `json:"batches"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if resp.Data.Total != 1 {
			t.Fatalf("expected 1 batch, got %d", resp.Data.Total)
		}
	})

	t.Run("list batch lines returns parsed rows", func(t *testing.T) {
		rec := call(t, srv, http.MethodGet, "/api/v1/admin/ledger/settlements/batches/"+firstBatchID+"/lines", "", &financeStaff)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		var resp struct {
			Data []struct {
				TransactionRef string `json:"transactionRef"`
				OrderID        string `json:"orderId"`
				NetAmountVND   int64  `json:"netAmountVnd"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if len(resp.Data) != 2 {
			t.Fatalf("expected 2 lines, got %d", len(resp.Data))
		}
		if resp.Data[0].OrderID != "O-660K" || resp.Data[0].NetAmountVND != 650_000 {
			t.Fatalf("unexpected line: %+v", resp.Data[0])
		}
	})

	t.Run("matching engine evaluates lines, flags SC11 discrepancy, and posts journal entries", func(t *testing.T) {
		rec := call(t, srv, http.MethodPost, "/api/v1/admin/ledger/settlements/batches/"+firstBatchID+"/match", "", &financeStaff)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d (%s)", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data struct {
				BatchID               string `json:"batchId"`
				TotalLines            int    `json:"totalLines"`
				MatchedLines          int    `json:"matchedLines"`
				DiscrepancyLines      int    `json:"discrepancyLines"`
				TotalDiscrepancyVND   int64  `json:"totalDiscrepancyVnd"`
				BatchStatus           string `json:"batchStatus"`
				JournalEntriesCreated int    `json:"journalEntriesCreated"`
				Results               []struct {
					LineNumber     int    `json:"lineNumber"`
					OrderID        string `json:"orderId"`
					DiscrepancyVND int64  `json:"discrepancyVnd"`
					Status         string `json:"status"`
				} `json:"results"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if resp.Data.TotalLines != 2 {
			t.Fatalf("expected 2 total lines, got %d", resp.Data.TotalLines)
		}
		if resp.Data.MatchedLines != 1 {
			t.Fatalf("expected 1 matched line, got %d", resp.Data.MatchedLines)
		}
		if resp.Data.DiscrepancyLines != 1 {
			t.Fatalf("expected 1 discrepancy line, got %d", resp.Data.DiscrepancyLines)
		}
		if resp.Data.TotalDiscrepancyVND != 3400 {
			t.Fatalf("expected 3400 discrepancy VND (SC11), got %d", resp.Data.TotalDiscrepancyVND)
		}
		if resp.Data.BatchStatus != "PARTIALLY_RECONCILED" {
			t.Fatalf("expected PARTIALLY_RECONCILED, got %s", resp.Data.BatchStatus)
		}
		if resp.Data.JournalEntriesCreated != 2 {
			t.Fatalf("expected 2 journal entries created, got %d", resp.Data.JournalEntriesCreated)
		}

		// Verify Account 1388 (Reconciliation Discrepancies) received 3,400 VND debit
		accRec := call(t, srv, http.MethodGet, "/api/v1/admin/ledger/accounts", "", &financeStaff)
		if accRec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", accRec.Code)
		}
		var accResp struct {
			Data []struct {
				AccountCode string `json:"accountCode"`
				BalanceVND  int64  `json:"balanceVnd"`
			} `json:"data"`
		}
		_ = json.Unmarshal(accRec.Body.Bytes(), &accResp)
		var bal1388 int64
		for _, a := range accResp.Data {
			if a.AccountCode == "1388" {
				bal1388 = a.BalanceVND
			}
		}
		if bal1388 != 3400 {
			t.Fatalf("expected account 1388 balance to be 3400 VND, got %d", bal1388)
		}
	})

	t.Run("reconciliation overview endpoint returns aggregated metrics", func(t *testing.T) {
		rec := call(t, srv, http.MethodGet, "/api/v1/admin/ledger/reconciliations/summary", "", &financeStaff)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d (%s)", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				TotalBatches        int   `json:"totalBatches"`
				TotalLinesProcessed int   `json:"totalLinesProcessed"`
				MatchedLines        int   `json:"matchedLines"`
				OpenDiscrepancies   int   `json:"openDiscrepancies"`
				TotalDiscrepancyVND int64 `json:"totalDiscrepancyVnd"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if resp.Data.TotalBatches != 1 {
			t.Fatalf("expected 1 batch, got %d", resp.Data.TotalBatches)
		}
		if resp.Data.TotalLinesProcessed != 2 {
			t.Fatalf("expected 2 lines, got %d", resp.Data.TotalLinesProcessed)
		}
		if resp.Data.MatchedLines != 1 {
			t.Fatalf("expected 1 matched, got %d", resp.Data.MatchedLines)
		}
		if resp.Data.OpenDiscrepancies != 1 {
			t.Fatalf("expected 1 open discrepancy, got %d", resp.Data.OpenDiscrepancies)
		}
		if resp.Data.TotalDiscrepancyVND != 3400 {
			t.Fatalf("expected 3400 discrepancy VND, got %d", resp.Data.TotalDiscrepancyVND)
		}
	})
}

func recordCollection(t *testing.T, repo *repository.LedgerRepository, orderID string, amountVND int64) {
	t.Helper()
	movement, entry, err := domain.PostMoneyEvent(domain.MoneyEvent{
		EventID: "evt-" + orderID, Kind: domain.KindCollection, Method: "PREPAID", OrderID: orderID, AmountVND: amountVND,
		OccurredAt: time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC),
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordMovement(t.Context(), movement, entry); err != nil {
		t.Fatal(err)
	}
}

func TestSettlementImportSourceAndRepeatedMatch(t *testing.T) {
	authtest.Configure(t)
	repo := repository.NewLedgerRepository(nil)
	srv := NewServer(repo, repository.NewSettlementRepository(nil), nil, nil, false)
	finance := auth.Identity{UserID: "fin-01", Roles: []string{"FINANCE"}, WarehouseScopes: []string{"ALL"}}
	csv := "transaction_ref,order_id,type,gross_amount_vnd,fee_amount_vnd,net_amount_vnd,transacted_at\nTX-1,O-1,COLLECTION,100000,1000,99000,2026-11-16\nTX-2,O-1,REFUND,100000,0,100000,2026-11-16"
	send := func(source string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"content": csv, "source": source})
		return call(t, srv, http.MethodPost, "/api/v1/admin/ledger/settlements/import", string(body), &finance)
	}

	if rec := send("CARRIER"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "line 2") {
		t.Fatalf("carrier refund = %d %s", rec.Code, rec.Body)
	}
	rec := send("")
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"source":"GATEWAY"`) {
		t.Fatalf("default source = %d %s", rec.Code, rec.Body)
	}
	var imported struct {
		Data struct {
			Batch struct {
				BatchID string `json:"batchId"`
			} `json:"batch"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &imported); err != nil {
		t.Fatal(err)
	}
	match := "/api/v1/admin/ledger/settlements/batches/" + imported.Data.Batch.BatchID + "/match"
	if rec := call(t, srv, http.MethodPost, match, "", &finance); rec.Code != http.StatusOK {
		t.Fatalf("match = %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, srv, http.MethodPost, match, "", &finance); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "ALREADY_MATCHED") {
		t.Fatalf("second match = %d %s", rec.Code, rec.Body)
	}
}
