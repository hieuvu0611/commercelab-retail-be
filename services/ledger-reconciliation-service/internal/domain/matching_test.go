package domain

import (
	"testing"
	"time"
)

var statementDay = time.Date(2026, 11, 16, 8, 30, 0, 0, time.UTC)

func own(id string, kind MovementKind, channel Channel, order string, amount int64) Movement {
	return Movement{MovementID: id, Kind: kind, Channel: channel, OrderID: order, AmountVND: amount, OccurredAt: statementDay, EntryID: "JE-" + id}
}

func statementLine(number int, order, lineType string, gross, fee, net int64) SettlementLine {
	return SettlementLine{BatchID: "BATCH-1", LineNumber: number, TransactionRef: "TX", OrderID: order, Type: lineType,
		GrossAmountVND: gross, FeeAmountVND: fee, NetAmountVND: net, TransactedAt: statementDay}
}

func postingsOf(entry JournalEntry) map[string]int64 {
	out := map[string]int64{}
	for _, p := range entry.Postings {
		if p.Direction == DirectionDebit {
			out[p.AccountCode] += p.AmountVND
		} else {
			out[p.AccountCode] -= p.AmountVND
		}
	}
	return out
}

func equalPostings(t *testing.T, entry JournalEntry, want map[string]int64) {
	t.Helper()
	if err := ValidateJournalEntry(entry); err != nil {
		t.Fatalf("invalid entry: %v", err)
	}
	got := postingsOf(entry)
	if len(got) != len(want) {
		t.Fatalf("postings = %v, want %v", got, want)
	}
	for code, amount := range want {
		if got[code] != amount {
			t.Fatalf("postings = %v, want %v", got, want)
		}
	}
}

func TestMatchLines(t *testing.T) {
	writtenOff := own("m1", KindCollection, ChannelGateway, "O-1", 660000)
	writtenOff.WrittenOffCaseID = "case-1"
	claimed := own("m1", KindCollection, ChannelGateway, "O-1", 660000)
	claimed.MatchedBatchID = "BATCH-0"
	for name, tc := range map[string]struct {
		source   Channel
		line     SettlementLine
		movement []Movement
		kind     CaseKind
		movedBy  string
		expected int64
		actual   int64
		diff     int64
		postings map[string]int64
	}{
		"gateway collection matched": {ChannelGateway, statementLine(1, "O-1", "COLLECTION", 100000, 1000, 99000),
			[]Movement{own("m1", KindCollection, ChannelGateway, "O-1", 100000)}, "", "m1", 99000, 99000, 0,
			map[string]int64{"1110": 99000, "6410": 1000, "1120": -100000}},
		"short by 3400": {ChannelGateway, statementLine(1, "O-1", "COLLECTION", 660000, 6600, 650000),
			[]Movement{own("m1", KindCollection, ChannelGateway, "O-1", 660000)}, CaseAmountMismatch, "m1", 653400, 650000, 3400,
			map[string]int64{"1110": 650000, "6410": 6600, "1388": 3400, "1120": -660000}},
		"partner reports another gross": {ChannelGateway, statementLine(1, "O-1", "COLLECTION", 600000, 6000, 594000),
			[]Movement{own("m1", KindCollection, ChannelGateway, "O-1", 660000)}, CaseAmountMismatch, "m1", 653400, 594000, 59400,
			map[string]int64{"1110": 594000, "6410": 6600, "1388": 59400, "1120": -660000}},
		"carrier collection matched": {ChannelCarrier, statementLine(1, "O-1", "COLLECTION", 500000, 5000, 495000),
			[]Movement{own("m1", KindCollection, ChannelCarrier, "O-1", 500000)}, "", "m1", 495000, 495000, 0,
			map[string]int64{"1110": 495000, "6420": 5000, "1310": -500000}},
		"refund matched": {ChannelGateway, statementLine(1, "O-1", "REFUND", 100000, 0, 100000),
			[]Movement{own("m1", KindRefund, ChannelGateway, "O-1", 100000)}, "", "m1", -100000, -100000, 0,
			map[string]int64{"1120": 100000, "1110": -100000}},
		"refund deducted more": {ChannelGateway, statementLine(1, "O-1", "REFUND", 105000, 0, 105000),
			[]Movement{own("m1", KindRefund, ChannelGateway, "O-1", 100000)}, CaseAmountMismatch, "m1", -100000, -105000, 5000,
			map[string]int64{"1120": 100000, "1388": 5000, "1110": -105000}},
		"refund deducted less": {ChannelGateway, statementLine(1, "O-1", "REFUND", 90000, 0, 90000),
			[]Movement{own("m1", KindRefund, ChannelGateway, "O-1", 100000)}, CaseAmountMismatch, "m1", -100000, -90000, -10000,
			map[string]int64{"1120": 100000, "3389": -10000, "1110": -90000}},
		"unknown collection": {ChannelGateway, statementLine(1, "O-9", "COLLECTION", 100000, 1000, 99000),
			nil, CaseExtra, "", 0, 99000, -99000, map[string]int64{"1110": 99000, "3389": -99000}},
		"unknown refund": {ChannelGateway, statementLine(1, "O-9", "REFUND", 100000, 0, 100000),
			nil, CaseExtra, "", 0, -100000, 100000, map[string]int64{"1388": 100000, "1110": -100000}},
		"already settled": {ChannelGateway, statementLine(1, "O-1", "COLLECTION", 660000, 6600, 653400),
			[]Movement{claimed}, CaseDuplicate, "", 0, 653400, -653400, map[string]int64{"1110": 653400, "3389": -653400}},
		"already written off": {ChannelGateway, statementLine(1, "O-1", "COLLECTION", 660000, 6600, 653400),
			[]Movement{writtenOff}, CaseDuplicate, "", 0, 653400, -653400, map[string]int64{"1110": 653400, "3389": -653400}},
		"other channel is not ours": {ChannelGateway, statementLine(1, "O-1", "COLLECTION", 100000, 1000, 99000),
			[]Movement{own("m1", KindCollection, ChannelCarrier, "O-1", 100000)}, CaseExtra, "", 0, 99000, -99000,
			map[string]int64{"1110": 99000, "3389": -99000}},
	} {
		t.Run(name, func(t *testing.T) {
			plan, err := MatchLines("BATCH-1", tc.source, []SettlementLine{tc.line}, tc.movement, "tester")
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Lines) != 1 || len(plan.Missing) != 0 {
				t.Fatalf("plan = %+v", plan)
			}
			got := plan.Lines[0]
			status := "MATCHED"
			if tc.kind != "" {
				status = "DISCREPANCY_OPEN"
			}
			if got.Kind != tc.kind || got.MovementID != tc.movedBy || got.Result.Status != status ||
				got.Result.ExpectedPayoutVND != tc.expected || got.Result.ActualPayoutVND != tc.actual || got.Result.DiscrepancyVND != tc.diff {
				t.Fatalf("outcome = %+v", got)
			}
			equalPostings(t, got.Entry, tc.postings)
		})
	}
}

func TestMatchLinesGivesEachRefundItsOwnAmount(t *testing.T) {
	movements := []Movement{own("a", KindRefund, ChannelGateway, "O-1", 100000), own("b", KindRefund, ChannelGateway, "O-1", 50000)}
	lines := []SettlementLine{statementLine(1, "O-1", "REFUND", 50000, 0, 50000), statementLine(2, "O-1", "REFUND", 100000, 0, 100000)}
	plan, err := MatchLines("BATCH-1", ChannelGateway, lines, movements, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Lines[0].MovementID != "b" || plan.Lines[1].MovementID != "a" || plan.Lines[0].Kind != "" || plan.Lines[1].Kind != "" {
		t.Fatalf("plan = %+v", plan.Lines)
	}
}

func TestMatchLinesMarksTheSecondLineAsDuplicateAndFindsMissingWithinThePeriod(t *testing.T) {
	endOfDay := time.Date(2026, 11, 16, 23, 59, 0, 0, CutoffLocation)
	nextDay := time.Date(2026, 11, 17, 0, 1, 0, 0, CutoffLocation)
	inPeriod := own("in", KindCollection, ChannelGateway, "O-2", 200000)
	inPeriod.OccurredAt = endOfDay
	later := own("later", KindCollection, ChannelGateway, "O-3", 300000)
	later.OccurredAt = nextDay
	movements := []Movement{own("m1", KindCollection, ChannelGateway, "O-1", 660000), inPeriod, later}
	lines := []SettlementLine{statementLine(1, "O-1", "COLLECTION", 660000, 6600, 653400), statementLine(2, "O-1", "COLLECTION", 660000, 6600, 653400)}
	plan, err := MatchLines("BATCH-1", ChannelGateway, lines, movements, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Lines[0].Kind != "" || plan.Lines[1].Kind != CaseDuplicate {
		t.Fatalf("lines = %+v", plan.Lines)
	}
	if len(plan.Missing) != 1 || plan.Missing[0].MovementID != "in" {
		t.Fatalf("missing = %+v", plan.Missing)
	}
	start, end := StatementPeriod(lines)
	if !start.Equal(time.Date(2026, 11, 16, 0, 0, 0, 0, CutoffLocation)) || end.Before(endOfDay) || !end.Before(nextDay) {
		t.Fatalf("period = %v .. %v", start, end)
	}
}
