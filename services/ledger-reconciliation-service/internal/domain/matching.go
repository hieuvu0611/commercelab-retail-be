package domain

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

const (
	MatchStatusMatched     = "MATCHED"
	MatchStatusDiscrepancy = "DISCREPANCY_OPEN"

	partnerFeePercent = 1
	defaultCarrierID  = "DEFAULT_CARRIER"
)

type LineOutcome struct {
	Line       SettlementLine
	MovementID string
	Kind       CaseKind
	Result     MatchResult
	Entry      JournalEntry
}

type MatchPlan struct {
	Lines   []LineOutcome
	Missing []Movement
}

func StatementPeriod(lines []SettlementLine) (time.Time, time.Time) {
	if len(lines) == 0 {
		return time.Time{}, time.Time{}
	}
	earliest, latest := lines[0].TransactedAt, lines[0].TransactedAt
	for _, line := range lines[1:] {
		if line.TransactedAt.Before(earliest) {
			earliest = line.TransactedAt
		}
		if line.TransactedAt.After(latest) {
			latest = line.TransactedAt
		}
	}
	start, _ := CutoffForDate(earliest)
	_, end := CutoffForDate(latest)
	return start, end
}

func MatchLines(batchID string, source Channel, lines []SettlementLine, movements []Movement, actor string) (MatchPlan, error) {
	own := slices.Clone(movements)
	own = slices.DeleteFunc(own, func(m Movement) bool { return m.Channel != source })
	slices.SortFunc(own, func(a, b Movement) int {
		return cmp.Or(a.OccurredAt.Compare(b.OccurredAt), cmp.Compare(a.MovementID, b.MovementID))
	})

	claimed := make(map[string]bool)
	found := make([]*Movement, len(lines))
	claim := func(accepts func(SettlementLine, Movement) bool) {
		for i, line := range lines {
			if found[i] != nil {
				continue
			}
			for j := range own {
				m := own[j]
				if sameTransaction(line, m) && isOpen(m) && !claimed[m.MovementID] && accepts(line, m) {
					found[i], claimed[m.MovementID] = &own[j], true
					break
				}
			}
		}
	}
	claim(func(line SettlementLine, m Movement) bool { return line.GrossAmountVND == m.AmountVND })
	claim(func(SettlementLine, Movement) bool { return true })

	plan := MatchPlan{Lines: make([]LineOutcome, 0, len(lines))}
	for i, line := range lines {
		var outcome LineOutcome
		var err error
		if found[i] != nil {
			outcome, err = settledOutcome(batchID, source, line, *found[i], actor)
		} else {
			known := slices.ContainsFunc(own, func(m Movement) bool { return sameTransaction(line, m) })
			outcome, err = unmatchedOutcome(batchID, line, known, actor)
		}
		if err != nil {
			return MatchPlan{}, fmt.Errorf("line %d: %w", line.LineNumber, err)
		}
		plan.Lines = append(plan.Lines, outcome)
	}

	start, end := StatementPeriod(lines)
	for _, m := range own {
		if isOpen(m) && !claimed[m.MovementID] && !m.OccurredAt.Before(start) && !m.OccurredAt.After(end) {
			plan.Missing = append(plan.Missing, m)
		}
	}
	return plan, nil
}

func sameTransaction(line SettlementLine, m Movement) bool {
	return line.OrderID == m.OrderID && line.Type == string(m.Kind)
}

func isOpen(m Movement) bool {
	return m.MatchedBatchID == "" && m.WrittenOffCaseID == ""
}

func matchEntryID(batchID string, lineNumber int) string {
	return fmt.Sprintf("je_match_%s_%d", batchID, lineNumber)
}

func settledOutcome(batchID string, source Channel, line SettlementLine, m Movement, actor string) (LineOutcome, error) {
	entryID := matchEntryID(batchID, line.LineNumber)
	var fee, expected, actual, difference int64
	var entry JournalEntry
	var err error
	switch {
	case m.Kind == KindRefund:
		expected, actual = -m.AmountVND, -line.NetAmountVND
		difference = expected - actual
		entry, err = NewRefundSettledEntry(entryID, line.OrderID, batchID, m.AmountVND, line.NetAmountVND, actor)
	default:
		fee = m.AmountVND * partnerFeePercent / 100
		expected, actual = m.AmountVND-fee, line.NetAmountVND
		difference = expected - actual
		if source == ChannelCarrier {
			entry, err = NewCODSettlementMatchedEntry(entryID, line.OrderID, batchID, defaultCarrierID, m.AmountVND, fee, line.NetAmountVND, difference, actor)
		} else {
			entry, err = NewSettlementMatchedEntry(entryID, line.OrderID, batchID, m.AmountVND, fee, line.NetAmountVND, difference, actor)
		}
	}
	if err != nil {
		return LineOutcome{}, err
	}
	var kind CaseKind
	message := fmt.Sprintf("Line #%d matched our record of %d VND", line.LineNumber, m.AmountVND)
	if difference != 0 {
		kind = CaseAmountMismatch
		message = fmt.Sprintf("Line #%d differs from our record: expected %d VND, partner reported %d VND", line.LineNumber, expected, actual)
	}
	return LineOutcome{
		Line: line, MovementID: m.MovementID, Kind: kind, Entry: entry,
		Result: matchResult(line, kind, fee, expected, actual, message),
	}, nil
}

func unmatchedOutcome(batchID string, line SettlementLine, known bool, actor string) (LineOutcome, error) {
	entryID := matchEntryID(batchID, line.LineNumber)
	actual := line.NetAmountVND
	build := NewUnmatchedReceiptEntry
	if line.Type == string(KindRefund) {
		actual, build = -line.NetAmountVND, NewUnmatchedPaymentEntry
	}
	entry, err := build(entryID, line.OrderID, batchID, line.NetAmountVND, actor)
	if err != nil {
		return LineOutcome{}, err
	}
	kind, message := CaseExtra, fmt.Sprintf("Line #%d has no record on our side", line.LineNumber)
	if known {
		kind, message = CaseDuplicate, fmt.Sprintf("Line #%d reports money that is already settled", line.LineNumber)
	}
	return LineOutcome{Line: line, Kind: kind, Entry: entry, Result: matchResult(line, kind, 0, 0, actual, message)}, nil
}

func matchResult(line SettlementLine, kind CaseKind, fee, expected, actual int64, message string) MatchResult {
	status := MatchStatusMatched
	if kind != "" {
		status = MatchStatusDiscrepancy
	}
	return MatchResult{
		LineNumber:        line.LineNumber,
		TransactionRef:    line.TransactionRef,
		OrderID:           line.OrderID,
		GrossAmountVND:    line.GrossAmountVND,
		CalculatedFeeVND:  fee,
		ExpectedPayoutVND: expected,
		ActualPayoutVND:   actual,
		DiscrepancyVND:    expected - actual,
		Status:            status,
		Message:           message,
	}
}
