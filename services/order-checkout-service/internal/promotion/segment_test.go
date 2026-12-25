package promotion

import (
	"context"
	"errors"
	"testing"
	"time"
)

func segmentCampaign(segment string) Campaign {
	return Campaign{
		CampaignID: "CAMP-SEG", Code: "SEG", Name: "Segment", DiscountType: TypeFixedAmount, DiscountValue: 10000,
		TotalQuota: 5, PerCustomerLimit: 1, AutoApply: true, Status: StatusActive, CustomerSegment: segment,
	}
}

func TestACampaignWithoutASupportedSegmentDiscountsNobody(t *testing.T) {
	input := EvalInput{UserID: "u-1", Lines: []EvalLine{{SkuID: "SKU-1", Quantity: 1, UnitPriceVND: 100000}}}
	for _, segment := range []string{SegmentVIP, "GOLD"} {
		for _, isNew := range []bool{true, false} {
			res := Evaluate([]Campaign{segmentCampaign(segment)}, nil, isNew, input, time.Now())
			if res.TotalDiscountVND != 0 || len(res.Applied) != 0 || len(res.Skipped) != 1 || res.Skipped[0].Reason != "SEGMENT_UNSUPPORTED" {
				t.Fatalf("%s: %+v", segment, res)
			}
		}
		store := NewMemoryStore(segmentCampaign(segment))
		if err := store.Reserve(context.Background(), "CAMP-SEG", "u-1", "O-1", 10000, time.Now()); !errors.Is(err, ErrUnsupportedSegment) {
			t.Fatalf("reserve %s = %v", segment, err)
		}
	}
}

func TestOnlySupportedSegmentsCanBeSaved(t *testing.T) {
	fields := Fields{Code: "SEG", Name: "Segment", DiscountType: TypeFixedAmount, DiscountValue: 1, TotalQuota: 1, PerCustomerLimit: 1, Status: StatusActive}
	for _, segment := range []string{"", SegmentAll, SegmentNewCustomer} {
		fields.CustomerSegment = segment
		if err := ValidateFields(fields, true); err != nil {
			t.Fatalf("%q: %v", segment, err)
		}
	}
	for _, segment := range []string{SegmentVIP, "GOLD", "all"} {
		fields.CustomerSegment = segment
		for _, isCreate := range []bool{true, false} {
			if err := ValidateFields(fields, isCreate); !errors.Is(err, ErrUnsupportedSegment) {
				t.Fatalf("%q: %v", segment, err)
			}
		}
	}
}
