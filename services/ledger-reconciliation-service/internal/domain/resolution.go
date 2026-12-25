package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	ErrSelfApproval      = errors.New("the proposer cannot approve this resolution")
	ErrCaseState         = errors.New("the case is not in a state that allows this action")
	ErrInvalidResolution = errors.New("cause, notes, evidence reference and an allowed account are required")
	ErrInvalidAssignment = errors.New("a due time and an owner of at most 64 characters are required")
)

const (
	CaseStatusOpen            = "OPEN"
	CaseStatusPendingApproval = "PENDING_APPROVAL"
	CaseStatusResolved        = "RESOLVED"

	defaultCompensatingAccount = "6410"
	maxOwnerLength             = 64
)

var compensatingAccounts = []string{"6410", "6420", "1110"}

func Propose(c ReconciliationCase, req ProposeResolutionRequest, actor string, now time.Time) (ReconciliationCase, error) {
	if c.Status != CaseStatusOpen {
		return c, ErrCaseState
	}
	cause := strings.TrimSpace(req.CauseCategory)
	notes := strings.TrimSpace(req.ResolutionNotes)
	evidence := strings.TrimSpace(req.EvidenceReference)
	account := req.CompensatingAccountCode
	if account == "" {
		account = defaultCompensatingAccount
	}
	if cause == "" || notes == "" || evidence == "" || !slices.Contains(compensatingAccounts, account) || req.WriteOff != (c.Kind == CaseMissing) {
		return c, ErrInvalidResolution
	}
	c.Status = CaseStatusPendingApproval
	c.CauseCategory, c.ResolutionNotes, c.EvidenceReference = cause, notes, evidence
	c.CompensatingAccount, c.WriteOff, c.RejectionNotes = account, req.WriteOff, ""
	c.ProposedBy, c.ProposedAt, c.UpdatedAt = actor, &now, now
	return c, nil
}

func Approve(c ReconciliationCase, movement *Movement, actor string, now time.Time) (ReconciliationCase, *JournalEntry, error) {
	if c.Status != CaseStatusPendingApproval {
		return c, nil, ErrCaseState
	}
	if c.Kind == CaseMissing && (movement == nil || !isOpen(*movement)) {
		return c, nil, ErrCaseState
	}
	if actor == c.ProposedBy {
		return c, nil, ErrSelfApproval
	}
	var entry JournalEntry
	var err error
	if c.Kind == CaseMissing {
		entry, err = NewWriteOffEntry("je_writeoff_"+c.CaseID, c.CaseID, *movement, c.CompensatingAccount, actor)
	} else {
		entry, err = NewCompensatingAdjustmentEntry("je_resolve_"+c.CaseID, c.CaseID, c.OrderID, c.DiscrepancyVND,
			c.CompensatingAccount, c.CauseCategory, c.ResolutionNotes, actor)
	}
	if err != nil {
		return c, nil, err
	}
	entry.Description += fmt.Sprintf(" (proposed by %s, approved by %s, evidence %s)", c.ProposedBy, actor, c.EvidenceReference)
	c.Status, c.ResolvedBy, c.ResolvedAt, c.UpdatedAt = CaseStatusResolved, actor, &now, now
	return c, &entry, nil
}

func Reject(c ReconciliationCase, notes, actor string, now time.Time) (ReconciliationCase, error) {
	if c.Status != CaseStatusPendingApproval {
		return c, ErrCaseState
	}
	notes = strings.TrimSpace(notes)
	if notes == "" || actor == "" {
		return c, ErrInvalidResolution
	}
	c.Status, c.RejectionNotes, c.UpdatedAt = CaseStatusOpen, notes, now
	return c, nil
}

func Assign(c ReconciliationCase, owner string, dueAt, now time.Time) (ReconciliationCase, error) {
	if c.Status == CaseStatusResolved {
		return c, ErrCaseState
	}
	owner = strings.TrimSpace(owner)
	if dueAt.IsZero() || len(owner) > maxOwnerLength {
		return c, ErrInvalidAssignment
	}
	due := dueAt.UTC()
	c.AssignedTo, c.ActionDueAt, c.UpdatedAt = owner, &due, now
	return c, nil
}
