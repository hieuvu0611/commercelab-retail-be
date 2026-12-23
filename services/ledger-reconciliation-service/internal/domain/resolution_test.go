package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var decidedAt = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)

func openCase(kind CaseKind, difference int64) ReconciliationCase {
	return ReconciliationCase{CaseID: "case-1", OrderID: "O-1", Status: CaseStatusOpen, Kind: kind, DiscrepancyVND: difference}
}

func proposal() ProposeResolutionRequest {
	return ProposeResolutionRequest{CauseCategory: "FEE_ADJUSTMENT", ResolutionNotes: "surcharge", EvidenceReference: "STMT-9"}
}

func TestProposeNeedsCauseNotesEvidenceAndAnAllowedAccount(t *testing.T) {
	for name, change := range map[string]func(*ProposeResolutionRequest){
		"no cause":         func(r *ProposeResolutionRequest) { r.CauseCategory = " " },
		"no notes":         func(r *ProposeResolutionRequest) { r.ResolutionNotes = "" },
		"no evidence":      func(r *ProposeResolutionRequest) { r.EvidenceReference = "  " },
		"other account":    func(r *ProposeResolutionRequest) { r.CompensatingAccountCode = "5110" },
		"write off a line": func(r *ProposeResolutionRequest) { r.WriteOff = true },
	} {
		request := proposal()
		change(&request)
		if _, err := Propose(openCase(CaseAmountMismatch, 3400), request, "maker", decidedAt); !errors.Is(err, ErrInvalidResolution) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Propose(openCase(CaseMissing, 3400), proposal(), "maker", decidedAt); !errors.Is(err, ErrInvalidResolution) {
		t.Errorf("a missing case was proposed without a write-off: %v", err)
	}
	got, err := Propose(openCase(CaseAmountMismatch, 3400), proposal(), "maker", decidedAt)
	if err != nil || got.Status != CaseStatusPendingApproval || got.ProposedBy != "maker" || got.ProposedAt == nil || got.CompensatingAccount != "6410" || got.EvidenceReference != "STMT-9" {
		t.Fatalf("proposed = %+v, %v", got, err)
	}
	if _, err := Propose(got, proposal(), "maker", decidedAt); !errors.Is(err, ErrCaseState) {
		t.Fatalf("second proposal = %v", err)
	}
}

func TestApproveAndRejectNeedASecondPersonAndAPendingProposal(t *testing.T) {
	open := openCase(CaseAmountMismatch, 3400)
	if _, _, err := Approve(open, nil, "checker", decidedAt); !errors.Is(err, ErrCaseState) {
		t.Fatalf("approve open = %v", err)
	}
	pending, err := Propose(open, proposal(), "maker", decidedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, entry, err := Approve(pending, nil, "maker", decidedAt); !errors.Is(err, ErrSelfApproval) || entry != nil {
		t.Fatalf("self approval = %+v, %v", entry, err)
	}
	approved, entry, err := Approve(pending, nil, "checker", decidedAt)
	if err != nil || approved.Status != CaseStatusResolved || approved.ResolvedBy != "checker" || approved.ResolvedAt == nil {
		t.Fatalf("approved = %+v, %v", approved, err)
	}
	equalPostings(t, *entry, map[string]int64{"6410": 3400, "1388": -3400})
	for _, part := range []string{"proposed by maker", "approved by checker", "STMT-9"} {
		if !strings.Contains(entry.Description, part) {
			t.Errorf("description %q lacks %q", entry.Description, part)
		}
	}
	if _, err := Reject(pending, " ", "checker", decidedAt); !errors.Is(err, ErrInvalidResolution) {
		t.Fatalf("reject without notes = %v", err)
	}
	rejected, err := Reject(pending, "wrong account", "checker", decidedAt)
	if err != nil || rejected.Status != CaseStatusOpen || rejected.RejectionNotes != "wrong account" {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}
	if _, err := Reject(rejected, "again", "checker", decidedAt); !errors.Is(err, ErrCaseState) {
		t.Fatalf("reject open = %v", err)
	}
}

func TestApproveAWriteOff(t *testing.T) {
	for name, tc := range map[string]struct {
		kind     MovementKind
		channel  Channel
		postings map[string]int64
	}{
		"gateway collection": {KindCollection, ChannelGateway, map[string]int64{"6410": 200000, "1120": -200000}},
		"carrier collection": {KindCollection, ChannelCarrier, map[string]int64{"6410": 200000, "1310": -200000}},
		"gateway refund":     {KindRefund, ChannelGateway, map[string]int64{"1120": 200000, "6410": -200000}},
	} {
		t.Run(name, func(t *testing.T) {
			movement := own("m1", tc.kind, tc.channel, "O-1", 200000)
			request := proposal()
			request.WriteOff = true
			pending, err := Propose(openCase(CaseMissing, 200000), request, "maker", decidedAt)
			if err != nil {
				t.Fatal(err)
			}
			approved, entry, err := Approve(pending, &movement, "checker", decidedAt)
			if err != nil || approved.Status != CaseStatusResolved || entry.EventType != "RECEIVABLE_WRITTEN_OFF" || !strings.Contains(entry.Description, "proposed by maker") {
				t.Fatalf("approved = %+v %+v %v", approved, entry, err)
			}
			equalPostings(t, *entry, tc.postings)
			movement.MatchedBatchID = "BATCH-2"
			if _, entry, err := Approve(pending, &movement, "checker", decidedAt); !errors.Is(err, ErrCaseState) || entry != nil {
				t.Fatalf("settled movement = %+v, %v", entry, err)
			}
		})
	}
}
