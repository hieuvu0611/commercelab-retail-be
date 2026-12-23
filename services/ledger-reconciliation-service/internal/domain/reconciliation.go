package domain

import (
	"time"
)

var (
	// CutoffLocation is Asia/Ho_Chi_Minh (UTC+7)
	CutoffLocation *time.Location
)

func init() {
	loc, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		loc = time.FixedZone("Asia/Ho_Chi_Minh", 7*3600)
	}
	CutoffLocation = loc
}

// CutoffForDate returns the start of day (00:00:00) and end of day (23:59:59.999999999) in Asia/Ho_Chi_Minh
func CutoffForDate(t time.Time) (time.Time, time.Time) {
	inLoc := t.In(CutoffLocation)
	start := time.Date(inLoc.Year(), inLoc.Month(), inLoc.Day(), 0, 0, 0, 0, CutoffLocation)
	end := time.Date(inLoc.Year(), inLoc.Month(), inLoc.Day(), 23, 59, 59, 999999999, CutoffLocation)
	return start, end
}

// MatchResult represents the evaluation result for a single settlement line
type MatchResult struct {
	LineNumber        int    `json:"lineNumber"`
	TransactionRef    string `json:"transactionRef"`
	OrderID           string `json:"orderId"`
	GrossAmountVND    int64  `json:"grossAmountVnd"`
	CalculatedFeeVND  int64  `json:"calculatedFeeVnd"`
	ExpectedPayoutVND int64  `json:"expectedPayoutVnd"`
	ActualPayoutVND   int64  `json:"actualPayoutVnd"`
	DiscrepancyVND    int64  `json:"discrepancyVnd"`
	Status            string `json:"status"` // "MATCHED" | "DISCREPANCY_OPEN"
	Message           string `json:"message"`
}

// BatchMatchSummary summarizes the reconciliation outcome of a settlement batch
type BatchMatchSummary struct {
	BatchID                string        `json:"batchId"`
	TotalLines             int           `json:"totalLines"`
	MatchedLines           int           `json:"matchedLines"`
	DiscrepancyLines       int           `json:"discrepancyLines"`
	TotalGrossVND          int64         `json:"totalGrossVnd"`
	TotalFeeVND            int64         `json:"totalFeeVnd"`
	TotalNetVND            int64         `json:"totalNetVnd"`
	TotalDiscrepancyVND    int64         `json:"totalDiscrepancyVnd"`
	JournalEntriesCreated  int           `json:"journalEntriesCreated"`
	BatchStatus            string        `json:"batchStatus"`
	Results                []MatchResult `json:"results"`
}

// ReconciliationOverview provides aggregate metrics for backoffice finance
type ReconciliationOverview struct {
	TotalBatches           int   `json:"totalBatches"`
	ReconciledBatches      int   `json:"reconciledBatches"`
	PendingBatches         int   `json:"pendingBatches"`
	TotalLinesProcessed    int   `json:"totalLinesProcessed"`
	MatchedLines           int   `json:"matchedLines"`
	OpenDiscrepancies      int   `json:"openDiscrepancies"`
	TotalDiscrepancyVND    int64 `json:"totalDiscrepancyVnd"`
}
