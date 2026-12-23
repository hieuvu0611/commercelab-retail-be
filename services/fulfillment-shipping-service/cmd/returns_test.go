package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/shipment"
)

var (
	dispatcher = auth.Identity{UserID: "dispatcher", Roles: []string{"DELIVERY_COORD"}}
	hcmManager = auth.Identity{UserID: "mgr-hcm", Roles: []string{"WAREHOUSE_MGR"}, WarehouseScopes: []string{"WH-HCM-01"}}
)

type returnStock struct {
	fakeStock
	steps []string
}

func (r *returnStock) ReceiveReturn(_ context.Context, key, warehouseID, skuID string, quantity int64) error {
	return r.step("receive", key, quantity)
}

func (r *returnStock) PassReturn(_ context.Context, key, warehouseID, skuID string, quantity int64) error {
	return r.step("pass", key, quantity)
}

func (r *returnStock) FailReturn(_ context.Context, key, warehouseID, skuID string, quantity int64) error {
	return r.step("fail", key, quantity)
}

func (r *returnStock) step(name, key string, quantity int64) error {
	r.steps = append(r.steps, fmt.Sprintf("%s %s %d", name, key, quantity))
	return r.err
}

func failedParcel(t *testing.T, orderID, method string) (*env, *eventRecorder, *returnStock, string) {
	t.Helper()
	e, recorder, id := dispatchedParcel(t, orderID, method, 100)
	stock := &returnStock{}
	e.srv = NewServer(Deps{Shipments: recorder, Stock: stock, WebhookSecret: webhookSecret, Timeline: e.tl})
	failDelivery(t, e, id)
	return e, recorder, stock, id
}

func failDelivery(t *testing.T, e *env, id string) {
	t.Helper()
	if rec := e.call(t, "POST", "/api/v1/admin/shipments/"+id+"/delivery-failed", `{"reason":"nobody home"}`, &dispatcher); rec.Code != 200 {
		t.Fatalf("delivery-failed: %d %s", rec.Code, rec.Body)
	}
}

func act(t *testing.T, e *env, id, action, body string, who *auth.Identity, want string) {
	t.Helper()
	rec := e.call(t, "POST", "/api/v1/admin/shipments/"+id+"/"+action, body, who)
	if v := decode[shipmentView](t, rec); rec.Code != 200 || v.Status != want {
		t.Fatalf("%s: %d %s", action, rec.Code, rec.Body)
	}
}

func countEvents(recorder *eventRecorder, eventType string) int {
	n := 0
	for _, ev := range recorder.codEvents() {
		if ev.EventType == eventType {
			n++
		}
	}
	return n
}

func openCases(t *testing.T, e *env) []string {
	t.Helper()
	list, _, err := e.store.ListCases(context.Background(), shipment.CaseFilter{Status: shipment.CaseOpen, AllWarehouses: true})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, c := range list {
		ids = append(ids, c.CaseID)
	}
	return ids
}

func TestRedeliveryClosesTheCaseAndASecondFailureOpensANewOne(t *testing.T) {
	e, recorder, _, id := failedParcel(t, "O-R1", "COD")
	if n := countEvents(recorder, events.EventPaymentCODCancelled); n != 0 {
		t.Fatalf("cash voided %d times on a failed delivery", n)
	}
	for range 2 {
		act(t, e, id, "redeliver", `{}`, &dispatcher, "IN_TRANSIT")
	}
	if cases := openCases(t, e); len(cases) != 0 {
		t.Fatalf("cases after redelivery: %v", cases)
	}
	failDelivery(t, e, id)
	if cases := openCases(t, e); len(cases) != 1 || cases[0] != "CASE-"+id+"-DELIVERY_FAILED-2" {
		t.Fatalf("cases after the second failure: %v", cases)
	}
	act(t, e, id, "redeliver", `{}`, &dispatcher, "IN_TRANSIT")
	act(t, e, id, "deliver", `{}`, &dispatcher, "DELIVERED")
	if n := countEvents(recorder, events.EventPaymentCODCollected); n != 1 {
		t.Fatalf("cash collected %d times", n)
	}
}

func TestAReturnedParcelIsReceivedOnceAndIgnoresLateNotices(t *testing.T) {
	e, recorder, stock, id := failedParcel(t, "O-R2", "COD")
	if rec := e.call(t, "POST", "/api/v1/admin/shipments/"+id+"/return-to-sender", `{"reason":" "}`, &dispatcher); rec.Code != 400 {
		t.Fatalf("blank reason: %d %s", rec.Code, rec.Body)
	}
	act(t, e, id, "return-to-sender", `{"reason":"refused"}`, &dispatcher, "RETURN_TO_SENDER")
	act(t, e, id, "return-to-sender", `{"reason":"refused"}`, &dispatcher, "RETURN_TO_SENDER")
	act(t, e, id, "deliver", `{}`, &dispatcher, "RETURN_TO_SENDER")
	if rec := e.carrier(t, `{"eventId":"late","shipmentId":"`+id+`","type":"DELIVERED"}`, "sign"); rec.Code != 200 {
		t.Fatalf("late notice: %d %s", rec.Code, rec.Body)
	}
	if n := countEvents(recorder, events.EventPaymentCODCancelled); n != 1 {
		t.Fatalf("cash voided %d times", n)
	}
	wrong := `{"lines":[{"skuId":"SKU-A","passedQuantity":2,"failedQuantity":1},{"skuId":"SKU-B","passedQuantity":1,"failedQuantity":0}]}`
	if rec := e.call(t, "POST", "/api/v1/admin/shipments/"+id+"/receive-return", wrong, &hcmStaff); rec.Code != 400 {
		t.Fatalf("too many units: %d %s", rec.Code, rec.Body)
	}
	body := `{"lines":[{"skuId":"SKU-A","passedQuantity":1,"failedQuantity":1},{"skuId":"SKU-B","passedQuantity":1,"failedQuantity":0}]}`
	for range 2 {
		act(t, e, id, "receive-return", body, &hcmStaff, "RETURNED_TO_WAREHOUSE")
	}
	want := []string{
		"receive " + id + ":receive:SKU-A 2", "pass " + id + ":pass:SKU-A 1", "fail " + id + ":fail:SKU-A 1",
		"receive " + id + ":receive:SKU-B 1", "pass " + id + ":pass:SKU-B 1",
	}
	if !slices.Equal(stock.steps, want) {
		t.Fatalf("stock steps = %q", stock.steps)
	}
	rec := e.stop(t, "O-R2", stopBody, true)
	if got := decode[stopResp](t, rec); got.Result != "RETURNED" {
		t.Fatalf("stop of a returned parcel: %d %s", rec.Code, rec.Body)
	}
}

func TestAReturnedParcelWithDeliveredUnitsIsTooLateToCancel(t *testing.T) {
	e, recorder, id := dispatchedParcel(t, "O-R3", "PREPAID", 0)
	stock := &returnStock{}
	e.srv = NewServer(Deps{Shipments: recorder, Stock: stock, WebhookSecret: webhookSecret, Timeline: e.tl})
	e.carrier(t, partialNotice(id, ""), "sign")
	act(t, e, id, "return-to-sender", `{"reason":"rest refused"}`, &dispatcher, "RETURN_TO_SENDER")
	body := `{"lines":[{"skuId":"SKU-A","passedQuantity":1,"failedQuantity":0},{"skuId":"SKU-B","passedQuantity":1,"failedQuantity":0}]}`
	act(t, e, id, "receive-return", body, &hcmStaff, "RETURNED_TO_WAREHOUSE")
	rec := e.stop(t, "O-R3", stopBody, true)
	if got := decode[stopResp](t, rec); got.Result != "TOO_LATE" {
		t.Fatalf("stop: %d %s", rec.Code, rec.Body)
	}
}

func splitOrder(t *testing.T, orderID string, first, second shipment.Status) (*env, *returnStock) {
	t.Helper()
	e := newEnv(t)
	stock := &returnStock{}
	e.srv = NewServer(Deps{Shipments: e.store, Stock: stock, Timeline: e.tl})
	for i, status := range []shipment.Status{first, second} {
		s, err := shipment.NewParcel(orderID, "user-1", "WH-HCM-01", "COD", 50, i+1, 2,
			[]shipment.Item{{SkuID: "SKU-A", Quantity: 1}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		s.Status = status
		if _, _, err := e.store.Create(context.Background(), s, "evt-"+s.ShipmentID); err != nil {
			t.Fatal(err)
		}
	}
	return e, stock
}

func TestStopBlockedParcelNeedsTheOtherParcelToHaveLeft(t *testing.T) {
	for _, other := range []shipment.Status{shipment.StatusHandedOver, shipment.StatusReturnedToWarehouse} {
		e, stock := splitOrder(t, "O-SB", shipment.StatusPickBlocked, other)
		for range 2 {
			act(t, e, "SHP-O-SB-1", "stop-blocked", `{}`, &hcmStaff, "STOPPED_FOR_CANCEL")
		}
		if len(stock.released) != 1 || stock.released[0] != "O-SB@WH-HCM-01" {
			t.Fatalf("released = %v", stock.released)
		}
		got := e.store.EventTypes("SHP-O-SB-1")
		if countOf(got, events.EventPaymentCODCancelled) != 1 {
			t.Fatalf("events = %v", got)
		}
	}
	e, stock := splitOrder(t, "O-SB2", shipment.StatusPickBlocked, shipment.StatusPicking)
	rec := e.call(t, "POST", "/api/v1/admin/shipments/SHP-O-SB2-1/stop-blocked", `{}`, &hcmStaff)
	if rec.Code != 409 || len(stock.released) != 0 {
		t.Fatalf("sibling still in the warehouse: %d %s", rec.Code, rec.Body)
	}
}

func TestOnlyABlockedParcelWhoseSiblingLeftOffersStop(t *testing.T) {
	for _, tc := range []struct {
		sibling shipment.Status
		want    bool
	}{{shipment.StatusHandedOver, true}, {shipment.StatusPicking, false}} {
		e, _ := splitOrder(t, "O-SF", shipment.StatusPickBlocked, tc.sibling)
		view := decode[shipmentView](t, e.call(t, "GET", "/api/v1/admin/shipments/SHP-O-SF-1", "", &hcmStaff))
		if view.StopAllowed != tc.want {
			t.Fatalf("%s: stopAllowed = %v", tc.sibling, view.StopAllowed)
		}
	}
}

func TestASplitOrderWithEveryParcelBackIsReportedReturned(t *testing.T) {
	for _, tc := range []struct {
		first, second shipment.Status
		want          string
	}{
		{shipment.StatusReturnedToWarehouse, shipment.StatusReturnedToWarehouse, "RETURNED"},
		{shipment.StatusReturnedToWarehouse, shipment.StatusStoppedForCancel, "RETURNED"},
		{shipment.StatusReturnedToWarehouse, shipment.StatusHandedOver, "TOO_LATE"},
	} {
		e, stock := splitOrder(t, "O-SR", tc.first, tc.second)
		rec := e.stop(t, "O-SR", stopBody, true)
		if got := decode[stopResp](t, rec); got.Result != tc.want || len(stock.released) != 0 {
			t.Fatalf("%s/%s: %d %s", tc.first, tc.second, rec.Code, rec.Body)
		}
	}
}

func TestDeliveryCoordinatorsReadShipmentsOfAnyWarehouse(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/api/v1/admin/shipments", "/api/v1/admin/shipments/SHP-O-2"} {
		if rec := e.call(t, "GET", path, "", &dispatcher); rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if list := decode[[]shipmentView](t, e.call(t, "GET", "/api/v1/admin/shipments", "", &dispatcher)); len(list) != 2 {
		t.Fatalf("list = %+v", list)
	}
	if rec := e.call(t, "POST", "/api/v1/admin/shipments/SHP-O-1/scan", `{}`, &dispatcher); rec.Code != 403 {
		t.Fatalf("scan: %d", rec.Code)
	}
	if rec := e.call(t, "POST", "/api/v1/admin/shipments/SHP-O-1/receive-return", `{}`, &hcmManager); rec.Code != 409 {
		t.Fatalf("receive before return: %d %s", rec.Code, rec.Body)
	}
}
