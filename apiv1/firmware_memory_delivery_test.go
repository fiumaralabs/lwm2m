package apiv1

import "testing"

func TestMemoryFirmwareDeliveryShared(t *testing.T) {
	firmware := NewMemoryFirmwareStore()
	delivery, ok := firmware.(FirmwareDeliveryStore)
	if !ok {
		t.Fatal("memory firmware store must share delivery totals")
	}
	delivery.AddFirmwareDelivery("a", "2026-01-01", 16)
	delivery.AddFirmwareDelivery("a", "2026-01-01", 4)
	if got := delivery.FirmwareDelivery("a")["2026-01-01"]; got != 20 {
		t.Fatalf("got %d want 20", got)
	}
	delivery.DeleteFirmwareDelivery("a")
	if len(delivery.FirmwareDelivery("a")) != 0 {
		t.Fatal("delete did not clear")
	}
}
