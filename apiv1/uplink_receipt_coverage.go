package apiv1

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

// UplinkWatermarkStore provides persisted receipt coverage bounds.
type UplinkWatermarkStore interface {
	UplinkWatermark(context.Context) (time.Time, time.Time, error)
}

func (o Options) uplinkReceiptCoverage(w http.ResponseWriter, r *http.Request) {
	gaps, ok := o.UplinkReceipts.(UplinkReceiptGapStore)
	if !ok || o.UplinkReceipts == nil || o.UplinkWatermark == nil {
		WriteProblem(w, 404, "not_found", "Uplink receipt coverage is disabled")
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
		WriteProblem(w, 400, "invalid_query", "Invalid receipt coverage window")
		return
	}
	start, mark, err := o.UplinkWatermark.UplinkWatermark(r.Context())
	if err != nil {
		WriteProblem(w, 500, "internal_error", "Unable to read receipt watermark")
		return
	}
	inflightBeforeEnd := o.Server == nil
	if o.Server != nil {
		if at, ok := o.Server.OldestInflightUplink(); ok {
			// An exchange accepted now may upgrade a receipt accepted up to
			// one deduplication lifetime earlier.
			inflightBeforeEnd = at.Add(-admission.ReceiptDedupWindow).Before(to)
		}
	}
	complete, reason := false, ""
	switch {
	case start.IsZero() || from.Before(start):
		reason = "before_coverage_start"
	case to.Add(admission.ReceiptDedupWindow).After(mark) || inflightBeforeEnd:
		reason = "watermark_not_reached"
	default:
		found, err := gaps.ReceiptGaps(r.Context(), TenantFrom(r.Context()), from, to)
		if err != nil {
			WriteProblem(w, 500, "internal_error", "Unable to list uplink receipt gaps")
			return
		}
		complete = true
		if from.Before(to) {
			for _, gap := range found {
				if gap.From.Before(to) && !gap.To.Before(from) {
					complete = false
					reason = "receipt_gap"
					break
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		From      time.Time `json:"from"`
		To        time.Time `json:"to"`
		Complete  bool      `json:"complete"`
		Watermark time.Time `json:"watermark"`
		Reason    string    `json:"reason"`
	}{from, to, complete, mark, reason})
}
