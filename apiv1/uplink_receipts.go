package apiv1

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/fiumaralabs/lwm2m/admission"
)

// UplinkReceiptStore lists tenant-scoped receipts in insertion order.
type UplinkReceiptStore interface {
	ListUplinkReceipts(context.Context, string, int64, int) ([]admission.UplinkReceipt, error)
}

type uplinkCursor struct {
	Version int    `json:"v"`
	Tenant  string `json:"t"`
	After   int64  `json:"a"`
}

func (o Options) uplinkReceipts(w http.ResponseWriter, r *http.Request) {
	if o.UplinkReceipts == nil {
		WriteProblem(w, 404, "not_found", "Uplink receipts are disabled")
		return
	}
	q := r.URL.Query()
	for k, v := range q {
		if (k != "limit" && k != "cursor") || len(v) != 1 {
			WriteProblem(w, 400, "invalid_query", "Invalid query parameter")
			return
		}
	}
	limit := 50
	if q.Has("limit") {
		var err error
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 500 {
			WriteProblem(w, 400, "invalid_limit", "limit must be between 1 and 500")
			return
		}
	}
	cursor := uplinkCursor{Version: 1, Tenant: TenantFrom(r.Context())}
	if q.Has("cursor") {
		var c uplinkCursor
		b, err := base64.RawURLEncoding.DecodeString(q.Get("cursor"))
		if err != nil || json.Unmarshal(b, &c) != nil || c.Version != 1 || c.Tenant != cursor.Tenant || c.After < 0 {
			WriteProblem(w, 400, "invalid_cursor", "Invalid pagination cursor")
			return
		}
		cursor = c
	}
	items, err := o.UplinkReceipts.ListUplinkReceipts(r.Context(), cursor.Tenant, cursor.After, limit)
	if err != nil {
		WriteProblem(w, 500, "internal_error", "Unable to list uplink receipts")
		return
	}
	if len(items) > 0 {
		cursor.After = items[len(items)-1].ID
	}
	b, _ := json.Marshal(cursor)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Items      []admission.UplinkReceipt `json:"items"`
		NextCursor string                    `json:"nextCursor"`
	}{items, base64.RawURLEncoding.EncodeToString(b)})
}
