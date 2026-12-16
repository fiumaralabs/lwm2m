package storetest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

// FirmwareContent verifies isolation, atomic upload and owned snapshots.
func FirmwareContent(t *testing.T, fresh func() apiv1.FirmwareStore) {
	t.Helper()
	s := fresh()
	c, ok := s.(apiv1.FirmwareContentStore)
	if !ok {
		t.Fatal("content unsupported")
	}
	_ = s.Create("a", apiv1.Firmware{ID: "fw", Status: "empty"})
	_ = s.Create("b", apiv1.Firmware{ID: "fw", Status: "empty"})
	data := []byte{1, 2, 3}
	if found, conflict := c.PutFirmwareContent("a", "fw", data); !found || conflict {
		t.Fatal(found, conflict)
	}
	sum := sha256.Sum256(data)
	r, ok := s.(apiv1.FirmwareRangeStore)
	if !ok {
		t.Fatal("range unsupported")
	}
	block, total, digest, ok := r.ReadFirmwareRange("a", "fw", 1, 1)
	if !ok || total != 3 || digest != hex.EncodeToString(sum[:]) || !bytes.Equal(block, []byte{2}) {
		t.Fatalf("range: %x %d %s %v", block, total, digest, ok)
	}
	f, ok := s.Get("a", "fw")
	if !ok || f.Status != "ready" || f.Size != int64(len(data)) || f.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("metadata: %+v, found=%v", f, ok)
	}
	data[0] = 9
	got, ok := c.GetFirmwareContent("a", "fw")
	if !ok || !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatal(got, ok)
	}
	got[0] = 9
	got, _ = c.GetFirmwareContent("a", "fw")
	if got[0] != 1 {
		t.Fatal("aliased read")
	}
	if _, ok := c.GetFirmwareContent("b", "fw"); ok {
		t.Fatal("cross-tenant read")
	}
	if found, conflict := c.PutFirmwareContent("a", "fw", data); !found || !conflict {
		t.Fatal(found, conflict)
	}
	if got, ok := c.GetFirmwareContent("a", "fw"); !ok || !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatal("rejected replacement changed content", got, ok)
	}
	if found, _ := c.PutFirmwareContent("b", "missing", data); found {
		t.Fatal("missing accepted")
	}
	s.Delete("a", "fw")
	if _, _, _, ok := r.ReadFirmwareRange("a", "fw", 0, 1); ok {
		t.Fatal("range survived deletion")
	}
	if _, ok := c.GetFirmwareContent("a", "fw"); ok {
		t.Fatal("content survived deletion")
	}
	if err := s.Create("a", apiv1.Firmware{ID: "fw", Status: "empty"}); err != nil {
		t.Fatal(err)
	}
	if found, conflict := c.PutFirmwareContent("a", "fw", []byte{}); !found || conflict {
		t.Fatal("empty upload", found, conflict)
	}
	_, total, digest, ok = r.ReadFirmwareRange("a", "fw", 0, 1)
	emptySum := sha256.Sum256(nil)
	if !ok || total != 0 || digest != hex.EncodeToString(emptySum[:]) {
		t.Fatal("stale range metadata after recreation", total, digest, ok)
	}
	if got, ok := c.GetFirmwareContent("a", "fw"); !ok || len(got) != 0 {
		t.Fatal("empty download", got, ok)
	}
	if err := s.Create("a", apiv1.Firmware{ID: "fw", Status: "empty"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.GetFirmwareContent("a", "fw"); ok {
		t.Fatal("content survived metadata replacement")
	}
}
