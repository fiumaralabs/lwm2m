// Package webhooks delivers signed CloudEvents. Start optionally owns polling.
// Queues, failure windows and cursors are in memory: a fresh
// dispatcher replays retained history, without durable receipts or recovery.
package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/id"
	"github.com/fiumaralabs/lwm2m/selector"
	"github.com/fiumaralabs/lwm2m/store"
)

var ErrClosed = errors.New("webhook dispatcher closed")

// ErrReset reports a retention gap; available history is still dispatched.
var ErrReset = errors.New("webhook event history reset")

// Options must be configured before use. Now must be concurrency-safe.
type Options struct {
	Now        func() time.Time
	Client     *http.Client
	Deliveries store.WebhookDeliveries
}
type Dispatcher struct {
	deliveries store.WebhookDeliveries
	tenant     string
	events     store.Events
	hooks      store.Webhooks
	devices    store.Devices
	now        func() time.Time
	client     *http.Client
	after      string
	lanes      map[[2]string][]*delivery
	serial     sync.Mutex
	life       context.Context
	cancel     context.CancelFunc
	worker     sync.WaitGroup
	started    bool
	failureMu  sync.Mutex
	failures   map[string]time.Time
}
type delivery struct {
	event       store.Event
	first, next time.Time
	delay       time.Duration
}

// New creates one tenant's dispatcher. It copies the client and disables all
// redirects to prevent forwarding signing material to another destination.
func New(tenant string, events store.Events, hooks store.Webhooks, devices store.Devices, o Options) *Dispatcher {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Client == nil {
		o.Client = http.DefaultClient
	}
	client := *o.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	life, cancel := context.WithCancel(context.Background())
	return &Dispatcher{deliveries: o.Deliveries, tenant: tenant, events: events, hooks: hooks, devices: devices, now: o.Now, client: &client, lanes: make(map[[2]string][]*delivery), life: life, cancel: cancel, failures: make(map[string]time.Time)}
}

// Start idempotently starts polling until parent cancellation or Close.
func (d *Dispatcher) Start(parent context.Context) error {
	d.serial.Lock()
	defer d.serial.Unlock()
	if d.life.Err() != nil {
		return ErrClosed
	}
	if d.started {
		return nil
	}
	d.started = true
	d.worker.Go(func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			if parent.Err() != nil || d.life.Err() != nil {
				return
			}
			_ = d.Dispatch(parent)
			select {
			case <-parent.Done():
				return
			case <-d.life.Done():
				return
			case <-ticker.C:
			}
		}
	})
	return nil
}

// Close is idempotent, cancels active requests and waits for Dispatch to exit.
func (d *Dispatcher) Close() error {
	d.cancel()
	d.serial.Lock()
	for key, q := range d.lanes {
		for _, item := range q {
			if item != nil {
				d.backlog(-1)
			}
		}
		delete(d.lanes, key)
	}
	d.serial.Unlock()
	d.worker.Wait()
	return nil
}

// Dispatch serializes polls, scans paginated history, then runs independent
// webhook/device lanes concurrently. Delivery failures are queued, not returned;
// polling errors, retention gaps and cancellation are returned to the caller.
func (d *Dispatcher) Dispatch(parent context.Context) error {
	d.serial.Lock()
	defer d.serial.Unlock()
	if d.life.Err() != nil {
		return ErrClosed
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(d.life, cancel)
	defer stop()
	var hooks []store.Webhook
	for cursor := ""; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, next, err := d.hooks.List(d.tenant, cursor, 500)
		if err != nil {
			return err
		}
		hooks = append(hooks, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	// No workers are active here. Failure windows span expired deliveries and
	// independent device lanes; any successful delivery resets the endpoint.
	for i, h := range hooks {
		first, failing := d.failures[h.ID]
		if h.Status != "active" {
			delete(d.failures, h.ID)
			continue
		}
		if !failing || d.now().Before(first.Add(72*time.Hour)) {
			continue
		}
		status := "disabled"
		updated, err := d.hooks.Patch(d.tenant, h.ID, store.WebhookPatch{Status: &status}, store.WebhookMatch{Required: true, Tags: []string{h.ETag()}})
		if errors.Is(err, store.ErrWebhookPrecondition) || errors.Is(err, store.ErrWebhookNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		hooks[i] = updated
		delete(d.failures, h.ID)
		if _, err := d.events.Append(d.tenant, "lwm2m.webhook.disabled", h.ID, json.RawMessage(`{"status":"disabled"}`)); err != nil {
			return err
		}
	}
	var result error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, reset, err := d.events.List(d.tenant, store.EventFilter{After: d.after, Limit: 500})
		if err != nil {
			return err
		}
		if reset {
			result = ErrReset
		}
		for _, e := range page {
			for _, h := range hooks {
				if d.matches(h, e) {
					key := [2]string{h.ID, e.Subject}
					d.lanes[key] = append(d.lanes[key], &delivery{event: e})
					d.backlog(1)
				}
			}
			d.after = e.Sequence
		}
		if len(page) < 500 {
			break
		}
	}
	var wg sync.WaitGroup
	// Workers own disjoint queue elements; only this goroutine writes the map.
	for key, q := range d.lanes {
		wg.Go(func() { d.run(ctx, key, q) })
	}
	wg.Wait()
	for key, q := range d.lanes {
		for len(q) > 0 && q[0] == nil {
			q = q[1:]
		}
		if len(q) == 0 {
			delete(d.lanes, key)
		} else {
			d.lanes[key] = q
		}
	}
	return errors.Join(result, ctx.Err())
}
func (d *Dispatcher) matches(h store.Webhook, e store.Event) bool {
	if h.Status != "active" {
		return false
	}
	matched := false
	for _, p := range h.Types {
		if e.Type == p || strings.HasSuffix(p, "*") && strings.HasPrefix(e.Type, strings.TrimSuffix(p, "*")) {
			matched = true
			break
		}
	}
	if !matched || h.Selector == "" {
		return matched
	}
	s, err := selector.Parse(h.Selector)
	if err != nil {
		return false
	}
	device, err := d.devices.Get(d.tenant, e.Subject)
	return err == nil && s.Matches(device.Labels)
}
func (d *Dispatcher) run(ctx context.Context, key [2]string, q []*delivery) {
	for i, item := range q {
		if ctx.Err() != nil {
			return
		}
		now := d.now()
		if item.delay != 0 && !now.Before(item.first.Add(24*time.Hour)) {
			q[i] = nil
			d.backlog(-1)
			continue
		}
		if now.Before(item.next) {
			return
		}
		h, err := d.hooks.Get(d.tenant, key[0])
		if errors.Is(err, store.ErrWebhookNotFound) {
			q[i] = nil
			d.backlog(-1)
			continue
		}
		if err != nil || h.Status != "active" {
			if err == nil {
				q[i] = nil
				d.backlog(-1)
				continue
			}
			return
		}
		if item.delay == 0 {
			item.first = now
		}
		success := d.send(ctx, h, item.event)
		if ctx.Err() != nil {
			return
		}
		d.failureMu.Lock()
		if success {
			delete(d.failures, h.ID)
		} else if _, ok := d.failures[h.ID]; !ok {
			d.failures[h.ID] = d.now()
		}
		d.failureMu.Unlock()
		if success {
			q[i] = nil
			d.backlog(-1)
			continue
		}
		if item.delay == 0 {
			item.delay = time.Second
		} else {
			item.delay = min(item.delay*2, time.Hour)
		}
		item.next = d.now().Add(item.delay)
		return
	}
}

// backlog is an optional observer on the deliveries store.
func (d *Dispatcher) backlog(delta int64) {
	if observer, ok := d.deliveries.(interface{ WebhookBacklog(int64) }); ok {
		observer.WebhookBacklog(delta)
	}
}

// DeliveryResult reports one attempt without exposing the destination URL or secret.
type DeliveryResult struct {
	HTTPStatus int     `json:"httpStatus"`
	LatencyMS  float64 `json:"latencyMs"`
	Error      string  `json:"error"`
}

// SendTest sends exactly one event using the same signing and timeout as normal deliveries.
func SendTest(ctx context.Context, h store.Webhook, e store.Event, opts ...Options) DeliveryResult {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	d := New(strings.TrimPrefix(e.Source, "/tenants/"), nil, nil, nil, o)
	defer d.Close()
	return d.sendAttempt(ctx, h, e)
}

func (d *Dispatcher) send(parent context.Context, h store.Webhook, e store.Event) bool {
	result := d.sendAttempt(parent, h, e)
	return result.Error == ""
}

// Retry sends the retained envelope once, including for disabled webhooks.
func Retry(ctx context.Context, tenant string, h store.Webhook, attempt store.WebhookDelivery, o Options) DeliveryResult {
	d := New(tenant, nil, nil, nil, o)
	defer d.Close()
	return d.sendEnvelope(ctx, h, store.Event{ID: attempt.EventID, Type: attempt.EventType}, attempt.Envelope)
}

func (d *Dispatcher) sendAttempt(parent context.Context, h store.Webhook, e store.Event) DeliveryResult {
	body, _ := json.Marshal(e)
	return d.sendEnvelope(parent, h, e, body)
}

func (d *Dispatcher) sendEnvelope(parent context.Context, h store.Webhook, e store.Event, body []byte) (result DeliveryResult) {
	start := time.Now()
	defer func() {
		result.LatencyMS = float64(time.Since(start)) / float64(time.Millisecond)
		if d.deliveries != nil {
			var status *int
			if result.HTTPStatus != 0 {
				n := result.HTTPStatus
				status = &n
			}
			d.deliveries.Append(d.tenant, h.ID, store.WebhookDelivery{Envelope: body, ID: id.New("del"), EventID: e.ID, EventType: e.Type, AttemptedAt: start.UTC(), Status: status, LatencyMS: result.LatencyMS, Error: result.Error})
		}
	}()
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if len(body) == 0 {
		return DeliveryResult{Error: "delivery failed"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		return DeliveryResult{Error: "delivery failed"}
	}
	now := d.now()
	timestamp := strconv.FormatInt(now.Unix(), 10)
	secrets := []string{h.Secret}
	for _, s := range h.PreviousSecrets {
		if s.ExpiresAt.After(now) {
			secrets = append(secrets, s.Secret)
		}
	}
	var signatures []string
	for _, secret := range secrets {
		if !strings.HasPrefix(secret, "whsec_") {
			return DeliveryResult{Error: "delivery failed"}
		}
		key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
		if err != nil || len(key) == 0 {
			return DeliveryResult{Error: "delivery failed"}
		}
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(e.ID + "." + timestamp + "."))
		mac.Write(body)
		signatures = append(signatures, "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	}
	req.Header.Set("Content-Type", "application/cloudevents+json")
	req.Header.Set("Webhook-Id", e.ID)
	req.Header.Set("Webhook-Timestamp", timestamp)
	req.Header.Set("Webhook-Signature", strings.Join(signatures, " "))
	res, err := d.client.Do(req)
	if err != nil {
		return DeliveryResult{Error: "delivery failed"}
	}
	res.Body.Close()
	result.HTTPStatus = res.StatusCode
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		result.Error = "receiver returned non-2xx status"
	}
	return result
}
