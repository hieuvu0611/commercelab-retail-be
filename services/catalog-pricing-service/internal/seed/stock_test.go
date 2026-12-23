package seed

import "testing"

func TestStockPlanCoversEverySkuWithAllAvailabilityStates(t *testing.T) {
	plan := StockPlan()
	want := 0
	for _, p := range Products() {
		want += len(p.SKUs())
	}
	if len(plan) != want+2 {
		t.Fatalf("plan has %d rows, want %d SKUs plus 2 northern scenario rows", len(plan), want)
	}
	seen := map[string]bool{}
	var out, low, in int
	for _, s := range plan {
		key := s.SkuID + "@" + s.WarehouseID
		if seen[key] {
			t.Fatalf("duplicate row %s", key)
		}
		seen[key] = true
		switch {
		case s.Qty == 0:
			out++
		case s.Qty <= 3:
			low++
		default:
			in++
		}
	}
	if out < 3 || low < 6 || in < 30 {
		t.Fatalf("states out/low/in = %d/%d/%d; the storefront needs a visible mix", out, low, in)
	}
}

func TestStockPlanHoldsTheScenarioQuantities(t *testing.T) {
	got := map[string]int64{}
	for _, s := range StockPlan() {
		got[s.SkuID+"@"+s.WarehouseID] = s.Qty
	}
	for key, want := range map[string]int64{
		"SKU-BALO-BLACK-20L@WH-HCM-01": 10, "SKU-BOTTLE-BLUE-500ML@WH-HCM-01": 20,
		"SKU-BALO-BLACK-20L@WH-HN-01": 5, "SKU-BOTTLE-BLUE-500ML@WH-HN-01": 10,
	} {
		if got[key] != want {
			t.Errorf("%s = %d, want %d", key, got[key], want)
		}
	}
}
