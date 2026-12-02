package apiv1

import (
	"encoding/json"
	"net/http"
)

func (o Options) info(w http.ResponseWriter, r *http.Request) {
	caps := make(map[string]bool, len(o.Capabilities)+1)
	for key, enabled := range o.Capabilities {
		caps[key] = enabled
	}
	caps["oscore"] = caps["oscore"] && o.OSCORECredentials != nil
	// EST and bootstrap also require their transport to be wired by the caller.
	caps["est"] = caps["est"] && o.ESTConfigs != nil
	caps["bootstrap"] = caps["bootstrap"] && o.BootstrapConfigs != nil && o.BootstrapCredentials != nil
	caps["firmware"] = o.Firmware != nil
	caps["timeseries"] = o.TimeSeries != nil
	caps["uplink_receipts"] = o.UplinkReceipts != nil
	o.Capabilities = caps
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(o)
}
