package obs

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

// Counters are process-local and contain only bounded, non-identifying labels.
type Counters struct {
	mu                   sync.Mutex
	operations           map[[2]string]uint64
	durations            map[[2]string]histogram
	deliveries           map[string]uint64
	backlog              int64
	registrations        map[string]uint64
	handshakes           uint64
	inboundCONDuplicates uint64
	receiptFailures      uint64
	udpRefused           map[string]uint64
}

var durationBuckets = [...]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

type histogram struct {
	buckets [len(durationBuckets)]uint64
	count   uint64
	sum     float64
}

// Process is the daemon's process-local metric registry.
var Process Counters

// InboundCONDuplicate records one observed duplicate confirmable message.
func (c *Counters) InboundCONDuplicate() {
	c.mu.Lock()
	c.inboundCONDuplicates++
	c.mu.Unlock()
}

var udpRefusals = map[string]bool{
	"peer_queue": true, "name_queue": true, "queue": true, "memory": true, "peers": true, "reply_dropped": true, "notification": true,
}

// UDPRefused records a message that the lean UDP transport did not answer.
func (c *Counters) UDPRefused(reason string) {
	if !udpRefusals[reason] {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.udpRefused == nil {
		c.udpRefused = make(map[string]uint64)
	}
	c.udpRefused[reason]++
}

// ReceiptPersistFailure records one uplink receipt persistence failure.
func (c *Counters) ReceiptPersistFailure() {
	c.mu.Lock()
	c.receiptFailures++
	c.mu.Unlock()
}

// DTLSHandshake records a successfully established DTLS association.
func (c *Counters) DTLSHandshake() {
	c.mu.Lock()
	c.handshakes++
	c.mu.Unlock()
}

var operationTypes = map[string]bool{
	"read": true, "write": true, "execute": true, "create": true, "delete": true, "discover": true, "write-attributes": true,
	"read-acl": true, "set-rights": true, "set-lifetime": true, "set-binding": true, "set-preferred-transport": true,
	"set-profile-hash-algorithm": true, "advertise-versions": true, "trigger-update": true, "trigger-bootstrap": true,
	"disable": true, "sync-clock": true, "firmware-reset": true, "raw": true,
}

// Registration records a registration lifecycle event with a bounded kind.
func (c *Counters) Registration(kind string) {
	switch kind {
	case "register", "update", "deregister", "expired":
	default:
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.registrations == nil {
		c.registrations = make(map[string]uint64)
	}
	c.registrations[kind]++
}

// Operation records a successful transition to a terminal status.
func (c *Counters) Operation(kind, status string) {
	if !operationTypes[kind] {
		return
	}
	switch status {
	case "succeeded", "failed", "timeout", "expired", "dropped", "cancelled":
	default:
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.operations == nil {
		c.operations = make(map[[2]string]uint64)
	}
	c.operations[[2]string{kind, status}]++
}

// OperationDuration records a terminal transition and its elapsed time.
func (c *Counters) OperationDuration(kind, status string, duration time.Duration) {
	if !operationTypes[kind] {
		return
	}
	switch status {
	case "succeeded", "failed", "timeout", "expired", "dropped", "cancelled":
	default:
		return
	}
	seconds := max(0, duration.Seconds())
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.operations == nil {
		c.operations = make(map[[2]string]uint64)
	}
	if c.durations == nil {
		c.durations = make(map[[2]string]histogram)
	}
	key := [2]string{kind, status}
	c.operations[key]++
	h := c.durations[key]
	h.count++
	h.sum += seconds
	for i, boundary := range durationBuckets {
		if seconds <= boundary {
			h.buckets[i]++
		}
	}
	c.durations[key] = h
}

type deliveryCounter struct {
	store.WebhookDeliveries
	counters *Counters
}

func (d deliveryCounter) Append(tenant, webhook string, delivery store.WebhookDelivery) {
	d.WebhookDeliveries.Append(tenant, webhook, delivery)
	result := "success"
	if delivery.Error != "" {
		result = "failure"
	}
	d.counters.mu.Lock()
	defer d.counters.mu.Unlock()
	if d.counters.deliveries == nil {
		d.counters.deliveries = make(map[string]uint64)
	}
	d.counters.deliveries[result]++
}

// WebhookBacklog adjusts the number of accepted, nonterminal deliveries.
func (d deliveryCounter) WebhookBacklog(delta int64) {
	d.counters.mu.Lock()
	d.counters.backlog += delta
	d.counters.mu.Unlock()
}

// WebhookDeliveries records each attempt while retaining the history store.
func (c *Counters) WebhookDeliveries(d store.WebhookDeliveries) store.WebhookDeliveries {
	return deliveryCounter{WebhookDeliveries: d, counters: c}
}

func (c *Counters) write(w io.Writer) {
	c.mu.Lock()
	operations := make(map[[2]string]uint64, len(c.operations))
	for k, v := range c.operations {
		operations[k] = v
	}
	durations := make(map[[2]string]histogram, len(c.durations))
	for k, v := range c.durations {
		durations[k] = v
	}
	deliveries := make(map[string]uint64, len(c.deliveries))
	for k, v := range c.deliveries {
		deliveries[k] = v
	}
	registrations := make(map[string]uint64, len(c.registrations))
	for k, v := range c.registrations {
		registrations[k] = v
	}
	backlog := c.backlog
	handshakes := c.handshakes
	inboundCONDuplicates := c.inboundCONDuplicates
	receiptFailures := c.receiptFailures
	udpRefused := maps.Clone(c.udpRefused)
	c.mu.Unlock()
	fmt.Fprintf(w, "# HELP lwm2m_admission_receipt_persist_failures_total Uplink receipt persistence failures.\n# TYPE lwm2m_admission_receipt_persist_failures_total counter\nlwm2m_admission_receipt_persist_failures_total %d\n", receiptFailures)
	fmt.Fprintf(w, "# HELP lwm2m_dtls_handshakes_total Successful DTLS handshakes.\n# TYPE lwm2m_dtls_handshakes_total counter\nlwm2m_dtls_handshakes_total %d\n", handshakes)
	fmt.Fprintf(w, "# HELP lwm2m_coap_retransmissions_total Server-observed duplicate inbound confirmable messages.\n# TYPE lwm2m_coap_retransmissions_total counter\nlwm2m_coap_retransmissions_total{direction=\"inbound\"} %d\n", inboundCONDuplicates)
	fmt.Fprint(w, "# HELP lwm2m_coap_udp_refused_total Messages that the lean UDP transport did not answer.\n# TYPE lwm2m_coap_udp_refused_total counter\n")
	for _, reason := range slices.Sorted(maps.Keys(udpRefused)) {
		fmt.Fprintf(w, "lwm2m_coap_udp_refused_total{reason=%q} %d\n", reason, udpRefused[reason])
	}
	fmt.Fprintf(w, "# HELP lwm2m_webhook_backlog Webhook deliveries awaiting a terminal state.\n# TYPE lwm2m_webhook_backlog gauge\nlwm2m_webhook_backlog %d\n", backlog)
	fmt.Fprint(w, "# HELP lwm2m_registration_events_total Registration lifecycle events.\n# TYPE lwm2m_registration_events_total counter\n")
	for _, kind := range []string{"register", "update", "deregister", "expired"} {
		if n := registrations[kind]; n > 0 {
			fmt.Fprintf(w, "lwm2m_registration_events_total{kind=%q} %d\n", kind, n)
		}
	}
	fmt.Fprint(w, "# HELP lwm2m_operations_total Operations reaching a terminal status.\n# TYPE lwm2m_operations_total counter\n")
	keys := make([][2]string, 0, len(operations))
	for key := range operations {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] == keys[j][0] {
			return keys[i][1] < keys[j][1]
		}
		return keys[i][0] < keys[j][0]
	})
	for _, k := range keys {
		fmt.Fprintf(w, "lwm2m_operations_total{type=%q,status=%q} %d\n", k[0], k[1], operations[k])
	}
	fmt.Fprint(w, "# HELP lwm2m_operation_duration_seconds Time from operation creation to terminal status.\n# TYPE lwm2m_operation_duration_seconds histogram\n")
	for _, k := range keys {
		h, ok := durations[k]
		if !ok {
			continue
		}
		for i, boundary := range durationBuckets {
			fmt.Fprintf(w, "lwm2m_operation_duration_seconds_bucket{kind=%q,status=%q,le=%q} %d\n", k[0], k[1], fmt.Sprint(boundary), h.buckets[i])
		}
		fmt.Fprintf(w, "lwm2m_operation_duration_seconds_bucket{kind=%q,status=%q,le=\"+Inf\"} %d\n", k[0], k[1], h.count)
		fmt.Fprintf(w, "lwm2m_operation_duration_seconds_sum{kind=%q,status=%q} %g\n", k[0], k[1], h.sum)
		fmt.Fprintf(w, "lwm2m_operation_duration_seconds_count{kind=%q,status=%q} %d\n", k[0], k[1], h.count)
	}
	fmt.Fprint(w, "# HELP lwm2m_webhook_deliveries_total Webhook delivery attempts.\n# TYPE lwm2m_webhook_deliveries_total counter\n")
	for _, result := range []string{"success", "failure"} {
		if n := deliveries[result]; n > 0 {
			fmt.Fprintf(w, "lwm2m_webhook_deliveries_total{result=%q} %d\n", result, n)
		}
	}
}
