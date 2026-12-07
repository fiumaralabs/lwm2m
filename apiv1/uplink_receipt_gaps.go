package apiv1

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

// UplinkReceiptGapStore optionally exposes potentially incomplete receipt intervals.
type UplinkReceiptGapStore interface {
	ReceiptGaps(context.Context, string, time.Time, time.Time) ([]admission.ReceiptGap, error)
}

type uplinkReceiptGap struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Reason string    `json:"reason"`
}

func (o Options) uplinkReceiptGaps(w http.ResponseWriter, r *http.Request) {
	store, ok := o.UplinkReceipts.(UplinkReceiptGapStore)
	if !ok || o.UplinkReceipts == nil {
		WriteProblem(w, 404, "not_found", "Uplink receipt gaps are disabled")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		WriteProblem(w, 405, "method_not_allowed", "Method not allowed")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q) != 2 || len(q["from"]) != 1 || len(q["to"]) != 1 {
		WriteProblem(w, 400, "invalid_query", "from and to are required")
		return
	}
	from, e1 := time.Parse(time.RFC3339Nano, q.Get("from"))
	to, e2 := time.Parse(time.RFC3339Nano, q.Get("to"))
	if e1 != nil || e2 != nil || from.IsZero() || to.IsZero() || to.Before(from) || to.Sub(from) > 31*24*time.Hour || !time.Unix(0, from.UnixNano()).Equal(from) || !time.Unix(0, to.UnixNano()).Equal(to) {
		WriteProblem(w, 400, "invalid_query", "Invalid receipt gap window")
		return
	}
	gaps, err := store.ReceiptGaps(r.Context(), TenantFrom(r.Context()), from, to)
	if err != nil {
		WriteProblem(w, 500, "internal_error", "Unable to list uplink receipt gaps")
		return
	}
	items := make([]uplinkReceiptGap, 0, len(gaps))
	for _, g := range gaps {
		items = append(items, uplinkReceiptGap{g.From, g.To, g.Reason})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Items []uplinkReceiptGap `json:"items"`
	}{items})
}
