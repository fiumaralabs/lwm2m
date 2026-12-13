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
	UplinkStreamEpoch(context.Context) (string, error)
	UplinkRetentionFloor(context.Context, string) (int64, error)
	UplinkCursorKnown(context.Context, string, int64) (bool, error)
}

type uplinkCursor struct {
	Version int    `json:"v"`
	Tenant  string `json:"t"`
	After   int64  `json:"a"`
	Epoch   string `json:"e"`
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
	epoch, err := o.UplinkReceipts.UplinkStreamEpoch(r.Context())
	if err != nil {
		WriteProblem(w, 500, "internal_error", "Unable to read uplink receipt stream")
		return
	}
	cursor := uplinkCursor{Version: 2, Tenant: TenantFrom(r.Context()), Epoch: epoch}
	floor, err := o.UplinkReceipts.UplinkRetentionFloor(r.Context(), cursor.Tenant)
	if err != nil {
		WriteProblem(w, 500, "internal_error", "Unable to read uplink retention floor")
		return
	}
	cursor.After = floor
	if q.Has("cursor") {
		var c uplinkCursor
		b, err := base64.RawURLEncoding.DecodeString(q.Get("cursor"))
		if err != nil || json.Unmarshal(b, &c) != nil || (c.Version != 1 && c.Version != 2) || c.Tenant != cursor.Tenant || c.After < 0 {
			WriteProblem(w, 400, "invalid_cursor", "Invalid pagination cursor")
			return
		}
		if c.Version == 1 || c.Epoch != epoch {
			WriteProblem(w, 409, "cursor_reset", "Uplink receipt stream has changed")
			return
		}
		if c.After < floor {
			WriteProblem(w, 409, "cursor_gap", "Uplink receipt cursor is below the retention floor")
			return
		}
		if c.After > floor {
			known, err := o.UplinkReceipts.UplinkCursorKnown(r.Context(), c.Tenant, c.After)
			if err != nil {
				WriteProblem(w, 500, "internal_error", "Unable to validate uplink cursor")
				return
			}
			if !known {
				if upgrades, ok := o.UplinkReceipts.(interface {
					UplinkUpgradeCursorKnown(context.Context, string, int64) (bool, error)
				}); ok {
					known, err = upgrades.UplinkUpgradeCursorKnown(r.Context(), c.Tenant, c.After)
					if err != nil {
						WriteProblem(w, 500, "internal_error", "Unable to validate uplink cursor")
						return
					}
				}
			}
			if !known {
				WriteProblem(w, 409, "cursor_reset", "Uplink receipt cursor is unknown")
				return
			}
		}
		cursor = c
	}
	items, err := o.UplinkReceipts.ListUplinkReceipts(r.Context(), cursor.Tenant, cursor.After, limit)
	if err != nil {
		WriteProblem(w, 500, "internal_error", "Unable to list uplink receipts")
		return
	}
	// The floor only moves forward. Re-read it after the page query so an
	// overlapping retention update cannot turn an incomplete page into success.
	latestFloor, err := o.UplinkReceipts.UplinkRetentionFloor(r.Context(), cursor.Tenant)
	if err != nil {
		WriteProblem(w, 500, "internal_error", "Unable to read uplink retention floor")
		return
	}
	if cursor.After < latestFloor {
		WriteProblem(w, 409, "cursor_gap", "Uplink receipt cursor is below the retention floor")
		return
	}
	floor = latestFloor
	if len(items) > 0 {
		cursor.After = items[len(items)-1].ID
	}
	b, _ := json.Marshal(cursor)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Items      []admission.UplinkReceipt `json:"items"`
		NextCursor string                    `json:"nextCursor"`
		Epoch      string                    `json:"streamEpoch"`
		Floor      int64                     `json:"retentionFloor"`
	}{items, base64.RawURLEncoding.EncodeToString(b), epoch, floor})
}
