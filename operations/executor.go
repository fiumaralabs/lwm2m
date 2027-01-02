package operations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/attr"
	"github.com/fiumaralabs/lwm2m/codec"
	"github.com/fiumaralabs/lwm2m/internal/regparam"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// Operations is the durable operation store contract. store.Operations aliases
// this interface to keep the executor independent of its implementations.
type Operations interface {
	Create(context.Context, string, Operation) error
	Get(context.Context, string, string) (Operation, error)
	List(context.Context, string, ListFilter, string, int) ([]Operation, string, error)
	Pending(context.Context, string, string) ([]Operation, error)
	Update(context.Context, string, string, Status, Change) error
}

// ExecutorOptions injects the lifecycle clock; nil uses time.Now. Scheduling
// uses real timers, while events and Wait also check the injected clock.
type ExecutorOptions struct {
	// OnTerminal observes a committed terminal transition.
	OnTerminal func(string, Status)
	// OnTerminalDuration observes the same transition with creation-to-terminal latency.
	OnTerminalDuration func(string, Status, time.Duration)
	// State records successful results before they become visible to Wait callers.
	// Record can be called for several devices at once.
	State  interface{ Record(Operation) error }
	Now    func() time.Time
	Logger *slog.Logger
}
type deviceKey struct{ tenant, device string }

// device is what the executor keeps for one device. Its lock is held during
// store calls for the device, so that its operations go out one at a time and
// in order. Functions named ...Locked need it.
type device struct {
	deviceKey
	mu       sync.Mutex
	busy     bool   // an operation is at the device
	sending  string // the operation in Submit; any other with a zero TTL has missed its chance
	timers   map[string]*time.Timer
	sessions map[string]string // reject operations belong to one registration
	unsure   map[string]*unsureOperation
	delay    time.Duration // the last wait for a retry, until an attempt succeeds
}

// Executor claims queued operations before asynchronously delivering them.
// Wire HandleEvent to Config.OnEvent and HandleQueued to Config.OnQueued.
type Executor struct {
	onTerminal         func(string, Status)
	onTerminalDuration func(string, Status, time.Duration)
	state              interface{ Record(Operation) error }
	logger             *slog.Logger
	probes             chan struct{} // limits the store calls of retries
	ctx                context.Context
	cancel             context.CancelFunc
	wg                 sync.WaitGroup
	srv                *server.Server
	st                 Operations
	now                func() time.Time
	reporting          sync.Mutex // callbacks never run concurrently

	// mu protects the fields below. It is never held during a store call, or
	// while waiting for the lock of a device.
	mu         sync.Mutex
	devices    map[deviceKey]*device
	retries    map[deviceKey]*retry
	waiting    map[[2]string]time.Time // results the store has not taken, since when
	waitingLog logLimit
	failures   int // since the last line of failureLog
	failureLog logLimit
}
type serverWriteRequest struct {
	LifetimeSeconds *uint32 `json:"lifetimeSeconds"`
	Binding         string  `json:"binding"`
	Suite           *uint8  `json:"suite"`
}
type request struct {
	Depth      *int                       `json:"depth"`
	Attributes map[string]json.RawMessage `json:"attributes"`
	Arguments  string                     `json:"arguments"`
	Paths      []string                   `json:"paths"`
	Path       string                     `json:"path"`
	Mode       string                     `json:"mode"`
	Values     []struct {
		Path  string          `json:"path"`
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	} `json:"values"`
}
type valueJSON struct {
	Timestamp *time.Time `json:"timestamp,omitempty"`
	Prefix    string     `json:"prefix,omitempty"`
	Path      string     `json:"path"`
	Type      string     `json:"type,omitempty"`
	Value     any        `json:"value,omitempty"`
}
type linkJSON struct {
	Path       string         `json:"path"`
	Attributes map[string]any `json:"attributes,omitempty"`
	Dim        *uint64        `json:"dim,omitempty"`
}
type resultJSON struct {
	Links     *[]linkJSON `json:"links,omitempty"`
	Location  string      `json:"location,omitempty"`
	decodeErr error
	Payload   []byte      `json:"payload,omitempty"`
	Format    string      `json:"format,omitempty"`
	Code      string      `json:"code"`
	Values    []valueJSON `json:"values,omitempty"`
}

// Store returns the operation store used by the executor.
func (e *Executor) Store() Operations { return e.st }

func NewExecutor(srv *server.Server, st Operations, opts ExecutorOptions) *Executor {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Executor{onTerminal: opts.OnTerminal, onTerminalDuration: opts.OnTerminalDuration, state: opts.State, logger: opts.Logger, retries: make(map[deviceKey]*retry), probes: make(chan struct{}, 4), waiting: make(map[[2]string]time.Time), ctx: ctx, cancel: cancel, srv: srv, st: st, now: opts.Now, devices: make(map[deviceKey]*device)}
}

// lock returns the device with its lock held, a new one if it is not known.
func (e *Executor) lock(k deviceKey) *device {
	e.mu.Lock()
	d := e.devices[k]
	if d == nil {
		d = &device{deviceKey: k}
		d.mu.Lock() // Before others can find it.
		e.devices[k] = d
		e.mu.Unlock()
		return d
	}
	e.mu.Unlock()
	d.mu.Lock()
	return d
}

// named returns the devices with an endpoint name, one per tenant.
func (e *Executor) named(endpoint string) []*device {
	e.mu.Lock()
	defer e.mu.Unlock()
	var ds []*device
	for k, d := range e.devices {
		if k.device == endpoint {
			ds = append(ds, d)
		}
	}
	return ds
}

// closed can become true at any time. Close then waits for the locks of all
// devices, so who holds one can still finish a store call and start a delivery.
func (e *Executor) closed() bool { return e.ctx.Err() != nil }

var ErrNotRegistered = server.ErrNotRegistered
var ErrInvalid = errors.New("operations: invalid operation")
var ErrConflict = errors.New("operations: operation is not queued")

// ErrStore is wrapped by Submit when a store failed before the operation was
// known to be stored. It says nothing about the request, and the operation can
// still turn up in the store: retry with the same ID.
var ErrStore = errors.New("operations: store failed")

type encodeError struct{ error }

// ErrPrefixUnsupported identifies an operation the server cannot route with a prefix.
// Deprecated: all currently supported operation types accept gateway prefixes.
type ErrPrefixUnsupported struct{ Type string }

func (e *ErrPrefixUnsupported) Error() string { return "operations: prefix unsupported for " + e.Type }

// Cancel atomically cancels only a queued operation; sent operations cannot be recalled.
func (e *Executor) Cancel(ctx context.Context, tenant, id string) (Operation, error) {
	o, err := e.st.Get(ctx, tenant, id)
	if err != nil {
		return o, err
	}
	if o.Status != Queued {
		return o, ErrConflict
	}
	d := e.lock(deviceKey{tenant, o.Device})
	defer d.mu.Unlock()
	err = e.update(ctx, o, Queued, Change{Status: Cancelled, At: e.now()})
	if errors.Is(err, ErrTransition) {
		// It was sent or ended while this waited for the device.
		if got, err := e.st.Get(ctx, tenant, id); err == nil {
			o = got
		}
		err = ErrConflict
	}
	if err != nil {
		return o, err
	}
	d.stopTimer(id)
	return e.st.Get(ctx, tenant, id)
}

// Submit persists an operation initialized by New. Delivery outlives ctx once
// accepted; TTL zero is claimed or expired before Submit returns. After an
// ErrStore the operation is still delivered if it turns out to be stored.
func (e *Executor) Submit(ctx context.Context, tenant string, o Operation) (Operation, error) {
	if e.closed() {
		return Operation{}, ErrClosed
	}
	if o.Type != "read" && o.Type != "write" && o.Type != "execute" && o.Type != "delete" && o.Type != "write-attributes" && o.Type != "sync-clock" && o.Type != "discover" && o.Type != "create" && o.Type != "set-lifetime" && o.Type != "set-binding" && o.Type != "set-preferred-transport" && o.Type != "set-profile-hash-algorithm" {
		return Operation{}, ErrInvalid
	}
	var q request
	if json.Unmarshal(o.Request, &q) != nil {
		return Operation{}, ErrInvalid
	}
	if o.Format != "" && (o.Type == "write" || o.Type == "create") {
		cf := format(o.Format)
		if cf == nil {
			return Operation{}, ErrInvalid
		}
		path := q.Path
		composite := o.Type == "write" && path == ""
		if composite {
			path = "/"
		}
		p, err := lwm2m.ParsePath(path)
		if err != nil {
			return Operation{}, ErrInvalid
		}
		nodes := make([]lwm2m.Node, 0, len(q.Values))
		for _, v := range q.Values {
			vp, err := lwm2m.ParsePath(v.Path)
			if err != nil {
				return Operation{}, ErrInvalid
			}
			kind := lwm2m.KindValue
			if v.Type == "" && len(v.Value) == 0 {
				kind = lwm2m.KindEmptyMultiple
				if vp.IsInstance() {
					kind = lwm2m.KindEmptyInstance
				}
			}
			nodes = append(nodes, lwm2m.Node{Path: vp, Kind: kind})
		}
		reg, _, err := server.Checked(e.srv.Store()).ByEndpointChecked(o.Device)
		if err != nil {
			return Operation{}, fmt.Errorf("%w: %w", ErrStore, err)
		}
		if err := server.CheckForcedWriteFormat(reg, p, nodes, cf, o.Type == "create" || q.Mode != "replace", composite, false); err != nil {
			return Operation{}, err
		}
	}
	var sw serverWriteRequest
	if strings.HasPrefix(o.Type, "set-") && json.Unmarshal(o.Request, &sw) != nil {
		return Operation{}, ErrInvalid
	}
	switch o.Type {
	case "set-lifetime":
		if sw.LifetimeSeconds == nil {
			return Operation{}, ErrInvalid
		}
	case "set-binding":
		if _, err := regparam.ParseBinding(sw.Binding, "1.2"); err != nil {
			return Operation{}, ErrInvalid
		}
	case "set-preferred-transport":
		if len(sw.Binding) != 1 || !strings.Contains("UTSNMH", sw.Binding) {
			return Operation{}, ErrInvalid
		}
	case "set-profile-hash-algorithm":
		if sw.Suite == nil {
			return Operation{}, ErrInvalid
		}
	}
	if o.Type == "discover" && q.Depth != nil && (*q.Depth < 0 || *q.Depth > 3) {
		return Operation{}, ErrInvalid
	}
	if o.Type == "create" {
		p, err := lwm2m.ParsePath(q.Path)
		if err != nil || !p.IsObject() || len(q.Values) == 0 {
			return Operation{}, ErrInvalid
		}
	}
	if o.Type == "sync-clock" {
		var body map[string]json.RawMessage
		if json.Unmarshal(o.Request, &body) != nil || body == nil || len(body) != 0 {
			return Operation{}, ErrInvalid
		}
	}
	if o.Type == "write-attributes" {
		p, err := lwm2m.ParsePath(q.Path)
		if err != nil {
			return Operation{}, ErrInvalid
		}
		if _, err = attributeQuery(p, q.Attributes); err != nil {
			return Operation{}, ErrInvalid
		}
	}
	paths := q.Paths
	if o.Type != "read" {
		paths = []string{q.Path}
		if o.Type == "sync-clock" {
			paths = []string{"/3/0/13"}
		}
		if o.Type == "set-lifetime" || o.Type == "set-binding" || o.Type == "set-preferred-transport" || o.Type == "set-profile-hash-algorithm" {
			paths = []string{"/1"}
		}
		if o.Type == "write" && q.Path == "" {
			paths = []string{"/"}
		}
	}
	if len(paths) == 0 {
		return Operation{}, ErrInvalid
	}
	for _, s := range paths {
		if p, err := lwm2m.ParsePath(s); err != nil || o.Type == "delete" && !p.IsInstance() {
			return Operation{}, ErrInvalid
		}
	}
	d := e.lock(deviceKey{tenant, o.Device})
	defer d.mu.Unlock()
	var session string
	if e.closed() {
		return Operation{}, ErrClosed
	}
	if o.WhenOffline == "reject" {
		r, ok, err := server.Checked(e.srv.Store()).ByEndpointChecked(o.Device)
		if err != nil {
			return Operation{}, fmt.Errorf("%w: %w", ErrStore, err)
		}
		if !ok {
			return Operation{}, ErrNotRegistered
		}
		session = r.ID
	}
	createErr := e.st.Create(ctx, tenant, o)
	// An earlier attempt may have stored it, with its own registration and expiry.
	if _, known := d.sessions[o.ID]; o.WhenOffline == "reject" && (createErr == nil || !known) {
		d.ownLocked(o.ID, session)
	}
	if createErr == nil || d.timers[o.ID] == nil {
		e.expireLaterLocked(d, o)
	}
	if createErr != nil {
		d.unsureLocked(o.ID, &unsureOperation{until: e.now().Add(unsureCreateTime), poll: retryDelay})
		e.retryLocked(d)
		return Operation{}, fmt.Errorf("%w: %w", ErrStore, createErr)
	}
	d.sending = o.ID
	err := e.kickLocked(d)
	d.sending = ""
	if o.TTLSeconds == 0 {
		// The immediate-send chance has ended. Use the conditional update
		// rather than a separate lookup.
		updateErr := e.update(ctx, o, Queued, Change{Status: Expired, At: e.now()})
		if updateErr == nil || errors.Is(updateErr, ErrTransition) {
			// A transition conflict means the operation was already claimed or
			// terminal. Neither case needs queued-only bookkeeping or expiry.
			d.stopTimer(o.ID)
		} else {
			err = errors.Join(err, updateErr)
			e.retryLocked(d)
		}
	}
	got, getErr := e.st.Get(ctx, tenant, o.ID)
	if getErr != nil {
		// Create succeeded: preserve the operation identity even if the final
		// lookup fails, because delivery may already be in progress.
		got = o
	}
	return got, errors.Join(err, getErr)
}

// Resume makes sure that a stored operation is delivered or expired, for a
// caller that finds it after a Submit that failed. It is safe to repeat: an
// operation is never sent twice. It returns the operation as last known.
func (e *Executor) Resume(ctx context.Context, tenant string, o Operation) Operation {
	if o.Status != Queued {
		return o
	}
	d := e.lock(deviceKey{tenant, o.Device})
	defer d.mu.Unlock()
	_ = e.kickLocked(d) // It has noted the failure and tries again.
	if got, err := e.st.Get(ctx, tenant, o.ID); err == nil {
		return got
	}
	return o
}
func (e *Executor) kick(d *device) {
	d.mu.Lock()
	defer d.mu.Unlock()
	_ = e.kickLocked(d)
}
func (e *Executor) kickLocked(d *device) (result error) {
	if e.closed() {
		return
	}
	defer func() {
		if !e.retrying(d.deviceKey) {
			d.delay = 0
		}
	}()
	e.forgetLocked(d)
	pending, err := e.st.Pending(e.ctx, d.tenant, d.device)
	if err != nil {
		e.storeFailed("pending", d.deviceKey, err)
		e.retryLocked(d)
		return err
	}
	e.resolveLocked(d, pending)
	if len(pending) == 0 {
		return
	}
	var live []Operation
	for _, o := range pending {
		if e.closed() {
			return
		}
		if d.timers[o.ID] == nil && e.now().Before(o.ExpiresAt) {
			e.expireLaterLocked(d, o)
		}
		expired, expireErr := e.expireLocked(d, o.ID)
		result = errors.Join(result, expireErr)
		if expireErr != nil {
			e.retryLocked(d)
			continue
		}
		if expired {
			continue
		}
		if o.WhenOffline == "reject" {
			r, ok, err := server.Checked(e.srv.Store()).ByEndpointChecked(o.Device)
			if err != nil {
				e.retryLookupLocked(d, err)
				return
			}
			if !ok || r.ID != d.sessions[o.ID] {
				if err := e.update(context.Background(), o, Queued, Change{Status: Dropped, At: e.now(), Error: &Error{Code: "queue_dropped", Message: server.ErrQueueDropped.Error()}}); err == nil {
					d.stopTimer(o.ID)
				} else {
					result = errors.Join(result, err)
					e.retryLocked(d)
				}
				continue
			}
		}
		live = append(live, o)
	}
	if d.busy || len(live) == 0 || e.closed() {
		return
	}
	awake, err := e.srv.AwakeChecked(d.device)
	if err != nil {
		e.retryLookupLocked(d, err)
		return
	}
	if !awake || e.closed() {
		return
	}
	for _, o := range live {
		session := d.sessions[o.ID]
		if err := e.update(context.Background(), o, Queued, Change{Status: Sent, At: e.now()}); err != nil {
			result = errors.Join(result, err)
			e.retryLocked(d)
			if errors.Is(err, ErrTransition) {
				continue
			}
			// It can be stored as sent, but then nobody sends it.
			d.unsureLocked(o.ID, &unsureOperation{claimed: true, reason: "the store did not confirm the delivery in time, so nothing was sent"})
			return
		}
		delete(d.unsure, o.ID)
		d.stopTimer(o.ID)
		d.busy = true
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			r, err := e.deliver(o, session)
			c := Change{Status: Succeeded, At: e.now()}
			if err != nil {
				c.Status = Failed
				c.Error = &Error{Code: "transport", Message: err.Error()}
				var enc *encodeError
				if errors.As(err, &enc) || o.Type == "write" && errors.Is(err, server.ErrBadRequest) {
					c.Error.Code = "encode"
				}
				if errors.Is(err, context.DeadlineExceeded) {
					c.Status = Timeout
					c.Error.Code = "timeout"
				}
				if errors.Is(err, server.ErrQueueDropped) || session != "" && errors.Is(err, server.ErrNotRegistered) {
					c.Status = Dropped
					c.Error = &Error{Code: "queue_dropped", Message: server.ErrQueueDropped.Error()}
				}
			} else {
				c.Result, _ = json.Marshal(r)
				if r.decodeErr != nil {
					c.Error = &Error{Code: "decode", Message: r.decodeErr.Error()}
				}
				if len(r.Code) > 0 && r.Code[0] != '2' {
					c.Status = Failed
					c.Error = &Error{Code: deviceErrorCodes[r.Code], Message: "device returned " + r.Code}
					if c.Error.Code == "" {
						c.Error.Code = r.Code
					}
				}
			}
			e.record(o, c)
			// The device has answered, so it is free before the result is seen.
			d.mu.Lock()
			d.busy = false
			d.mu.Unlock()
			e.finish(d, o, c)
		}()
		return
	}
	return
}
func (e *Executor) deliver(o Operation, session string) (outResult resultJSON, deliveryErr error) {
	ctx := e.ctx
	if session != "" {
		ctx = server.WithRegistration(ctx, session)
	}
	var q request
	if err := json.Unmarshal(o.Request, &q); err != nil {
		return resultJSON{}, err
	}
	var r *server.Response
	var err error
	var sw serverWriteRequest
	if strings.HasPrefix(o.Type, "set-") {
		if err := json.Unmarshal(o.Request, &sw); err != nil {
			return resultJSON{}, err
		}
	}
	if o.Type == "write" || o.Type == "create" {
		preparing := true
		defer func() {
			if preparing && deliveryErr != nil {
				deliveryErr = &encodeError{deliveryErr}
			}
		}()
		if o.Format != "" && format(o.Format) == nil {
			return resultJSON{}, codec.ErrUnsupportedFormat
		}
		path := q.Path
		if path == "" {
			path = "/"
		}
		p, pe := lwm2m.ParsePath(path)
		if pe != nil {
			return resultJSON{}, pe
		}
		var nodes []lwm2m.Node
		for _, v := range q.Values {
			vp, pe := lwm2m.ParsePath(v.Path)
			if pe != nil {
				return resultJSON{}, pe
			}
			if v.Type == "" && len(v.Value) == 0 {
				kind := lwm2m.KindEmptyMultiple
				if vp.IsInstance() {
					kind = lwm2m.KindEmptyInstance
				} else if !vp.IsResource() {
					return resultJSON{}, ErrInvalid
				}
				nodes = append(nodes, lwm2m.Node{Path: vp, Kind: kind})
				continue
			}
			kind := v.Type
			if kind == "" {
				reg, ok, err := server.Checked(e.srv.Store()).ByEndpointChecked(o.Device)
				if err != nil {
					preparing = false // Not a fault of the request.
					return resultJSON{}, err
				}
				if ok && e.srv.Config().Schema != nil {
					if schema := e.srv.Config().Schema(reg); schema != nil {
						if def, ok := schema.Resource(vp); ok {
							kind = def.Type.String()
						}
					}
				}
			}
			n, err := decodeValue(kind, v.Value)
			if err != nil {
				return resultJSON{}, err
			}
			nodes = append(nodes, lwm2m.ValueNode(vp, n))
		}
		mode := server.PartialUpdate
		cf := format(o.Format)
		if cf == nil && q.Path == "" {
			f := lwm2m.FormatSenMLCBOR
			cf = &f
		}
		autoCreate := false
		if o.Type == "create" {
			for _, n := range nodes {
				if n.Path.IsInstance() && n.Kind != lwm2m.KindEmptyInstance {
					autoCreate = true
					break
				}
			}
		}
		if cf != nil && !autoCreate {
			c, err := codec.For(*cf)
			if err != nil {
				return resultJSON{}, err
			}
			reg, ok, err := server.Checked(e.srv.Store()).ByEndpointChecked(o.Device)
			if err != nil {
				preparing = false
				return resultJSON{}, err
			}
			if ok {
				c = codec.WithRoot(c, reg.RootPath)
			}
			if _, err := c.Encode(p, nodes); err != nil {
				return resultJSON{}, err
			}
		}
		preparing = false
		if q.Mode == "replace" {
			mode = server.Replace
		}
		if o.Type == "create" {
			r, err = e.srv.CreateWithPrefix(ctx, o.Device, p, nodes, format(o.Format), o.Prefix)
		} else if q.Path == "" {
			r, err = e.srv.WriteCompositeWithPrefix(ctx, o.Device, nodes, format(o.Format), o.Prefix)
		} else {
			r, err = e.srv.Write(ctx, o.Device, p, nodes, server.WriteOptions{Mode: mode, Format: format(o.Format), Prefix: o.Prefix})
		}
		if o.Type == "write" && err == nil && r != nil {
			r.Nodes = nodes
		}
	} else if o.Prefix != "" && strings.HasPrefix(o.Type, "set-") {
		var rid uint16
		var value lwm2m.Value
		switch o.Type {
		case "set-lifetime":
			rid, value = 1, lwm2m.Integer(int64(*sw.LifetimeSeconds))
		case "set-binding":
			rid, value = 7, lwm2m.String(sw.Binding)
		case "set-preferred-transport":
			rid, value = 22, lwm2m.String(sw.Binding)
		case "set-profile-hash-algorithm":
			rid, value = 27, lwm2m.Unsigned(uint64(*sw.Suite))
		}
		r, err = e.srv.WriteServerResourceWithPrefix(ctx, o.Device, o.Prefix, rid, value)
	} else if o.Type == "set-lifetime" {
		r, err = e.srv.SetLifetime(ctx, o.Device, time.Duration(*sw.LifetimeSeconds)*time.Second)
	} else if o.Type == "set-binding" {
		r, err = e.srv.SetBinding(ctx, o.Device, sw.Binding)
	} else if o.Type == "set-preferred-transport" {
		r, err = e.srv.SetPreferredTransport(ctx, o.Device, sw.Binding)
	} else if o.Type == "set-profile-hash-algorithm" {
		r, err = e.srv.SetProfileHashAlgorithm(ctx, o.Device, *sw.Suite)
	} else if o.Type == "discover" {
		p, _ := lwm2m.ParsePath(q.Path)
		r, err = e.srv.DiscoverWithPrefix(ctx, o.Device, p, q.Depth, o.Prefix)
	} else if o.Type == "write-attributes" {
		p, _ := lwm2m.ParsePath(q.Path)
		query, qe := attributeQuery(p, q.Attributes)
		if qe != nil {
			return resultJSON{}, qe
		}
		r, err = e.srv.WriteAttributesWithPrefix(ctx, o.Device, p, query, o.Prefix)
	} else if o.Type == "sync-clock" {
		p := lwm2m.MustParsePath("/3/0/13")
		r, err = e.srv.Write(ctx, o.Device, p, []lwm2m.Node{lwm2m.ValueNode(p, lwm2m.Time(e.now().Unix()))}, server.WriteOptions{Mode: server.Replace, Prefix: o.Prefix})
	} else if o.Type == "delete" {
		p, pe := lwm2m.ParsePath(q.Path)
		if pe != nil {
			return resultJSON{}, pe
		}
		r, err = e.srv.DeleteWithPrefix(ctx, o.Device, p, o.Prefix)
	} else if o.Type == "execute" {
		p, pe := lwm2m.ParsePath(q.Path)
		if pe != nil {
			return resultJSON{}, pe
		}
		r, err = e.srv.ExecuteWithPrefix(ctx, o.Device, p, q.Arguments, o.Prefix)
	} else {
		p, pe := lwm2m.ParsePath(q.Paths[0])
		if pe != nil {
			return resultJSON{}, pe
		}
		if len(q.Paths) > 1 {
			var paths []lwm2m.Path
			for _, s := range q.Paths {
				p, _ := lwm2m.ParsePath(s)
				paths = append(paths, p)
			}
			r, err = e.srv.ReadCompositeWithPrefix(ctx, o.Device, paths, server.CompositeOptions{Accept: format(o.Accept)}, o.Prefix)
		} else {
			r, err = e.srv.Read(ctx, o.Device, p, server.ReadOptions{Accept: format(o.Accept), Prefix: o.Prefix})
		}
	}
	if err != nil {
		return resultJSON{}, err
	}
	out := resultJSON{Code: server.CodeString(r.Code), decodeErr: r.DecodeErr}
	if o.Type == "create" && len(r.Location) > 0 {
		out.Location = "/" + strings.Join(r.Location, "/")
	}
	if r.DecodeErr != nil || len(r.Nodes) == 0 {
		out.Payload = r.Payload
	}
	if r.HasFormat {
		for name, f := range formats {
			if r.ContentFormat.Canonical() == f {
				out.Format = name
				break
			}
		}
	}
	if o.Type == "discover" && r.Code == codes.Content && out.decodeErr == nil {
		links, parseErr := discoverLinks(r.Payload)
		out.decodeErr = parseErr
		if parseErr == nil {
			out.Links = &links
		}
	}
	out.Values = ObservationValues(r.Nodes)
	return out, nil
}

func discoverLinks(payload []byte) ([]linkJSON, error) {
	ls, err := link.Parse(string(payload))
	if err != nil {
		return nil, err
	}
	out := make([]linkJSON, 0, len(ls))
	for _, l := range ls {
		item := linkJSON{Path: l.URI}
		for _, p := range l.Params {
			a, known, err := attr.ParseLinkParam(p.Name, p.Value, p.HasValue)
			if err != nil {
				return nil, err
			}
			var value any = p.Value
			if known {
				value = a.Value
			}
			if p.Name == "dim" {
				dim := value.(uint64)
				item.Dim = &dim
				continue
			}
			if item.Attributes == nil {
				item.Attributes = make(map[string]any)
			}
			item.Attributes[p.Name] = value
		}
		out = append(out, item)
	}
	return out, nil
}

// ObservationValues uses the operation value projection for notification payloads.
func ObservationValues(nodes []lwm2m.Node) []valueJSON {
	values := make([]valueJSON, 0, len(nodes))
	for _, n := range nodes {
		v := valueJSON{Path: n.Path.String(), Type: n.Value.Type.String(), Value: encodeValue(n.Value)}
		v.Prefix = n.Prefix
		if n.HasTime {
			at := time.Unix(0, int64(n.Time*1e9)).UTC()
			v.Timestamp = &at
		}
		if n.Kind != lwm2m.KindValue {
			v.Type = ""
			v.Value = nil
		}
		values = append(values, v)
	}
	return values
}
func (e *Executor) HandleEvent(ev server.Event) {
	switch v := ev.(type) {
	case server.Registered:
		e.dropRegistration(v.Replaced)
		e.HandleQueued(v.Registration)
	case server.Deregistered:
		e.dropRegistration(v.Registration)
	case server.Updated:
		e.HandleQueued(v.Registration)
	case server.Awake:
		e.HandleQueued(v.Registration)
	}
}
func (e *Executor) HandleQueued(r *server.Registration) {
	if r == nil {
		return
	}
	for _, d := range e.named(r.Endpoint) {
		e.kick(d)
	}
}

func (e *Executor) dropRegistration(r *server.Registration) {
	if r == nil {
		return
	}
	for _, d := range e.named(r.Endpoint) {
		d.mu.Lock()
		e.dropRegistrationLocked(d, r.ID)
		d.mu.Unlock()
	}
}

func (e *Executor) dropRegistrationLocked(d *device, registration string) {
	if e.closed() {
		return
	}
	pending, err := e.st.Pending(e.ctx, d.tenant, d.device)
	if err != nil {
		e.storeFailed("pending", d.deviceKey, err)
		e.retryLocked(d)
		return
	}
	for _, o := range pending {
		if o.WhenOffline != "reject" || d.sessions[o.ID] != registration || e.closed() {
			continue
		}
		if e.update(context.Background(), o, Queued, Change{Status: Dropped, At: e.now(), Error: &Error{Code: "queue_dropped", Message: server.ErrQueueDropped.Error()}}) == nil {
			d.stopTimer(o.ID)
		} else {
			e.retryLocked(d)
		}
	}
}

// Wait returns a terminal operation or its current stored state with ctx.Err().
// When the store fails it returns that error with the state it read last, which
// is empty if it read none.
// Cancelling a wait never cancels the operation or its delivery.
func (e *Executor) Wait(ctx context.Context, tenant, id string) (Operation, error) {
	var last Operation
	for delay := time.Millisecond; ; delay = min(2*delay, maxWaitPoll) {
		o, err := e.current(tenant, id)
		if err != nil {
			return last, err
		}
		if o.Status != Queued && o.Status != Sent {
			return o, nil
		}
		last = o
		select {
		case <-ctx.Done():
			o, err = e.st.Get(context.Background(), tenant, id)
			if err != nil {
				return last, err
			}
			return o, ctx.Err()
		case <-time.After(delay):
		}
	}
}

var deviceErrorCodes = map[string]string{
	"4.00": "bad_request", "4.01": "unauthorized", "4.02": "bad_option",
	"4.03": "forbidden", "4.04": "not_found", "4.05": "method_not_allowed",
	"4.06": "not_acceptable", "4.08": "request_entity_incomplete",
	"4.12": "precondition_failed", "4.13": "request_entity_too_large",
	"4.15": "unsupported_content_format", "5.00": "internal_server_error",
	"5.01": "not_implemented", "5.03": "service_unavailable",
}

var formats = map[string]lwm2m.ContentFormat{"text": 0, "link-format": 40, "opaque": 42, "cbor": 60, "senml-json": 110, "senml-cbor": 112, "senml-etch-json": 320, "senml-etch-cbor": 322, "tlv": 11542, "oma-json": 11543, "lwm2m-cbor": 11544}

func format(s string) *lwm2m.ContentFormat {
	f, ok := formats[s]
	if !ok {
		return nil
	}
	return &f
}
func decodeValue(kind string, raw json.RawMessage) (lwm2m.Value, error) {
	typ, err := lwm2m.ParseType(kind)
	v := lwm2m.Value{Type: typ}
	if err != nil {
		return v, err
	}
	s := strings.Trim(string(raw), `"`)
	switch typ {
	case lwm2m.TypeString, lwm2m.TypeCorelnk:
		err = json.Unmarshal(raw, &v.Str)
	case lwm2m.TypeInteger:
		v.Int, err = strconv.ParseInt(s, 10, 64)
	case lwm2m.TypeUnsigned:
		v.Uint, err = strconv.ParseUint(s, 10, 64)
	case lwm2m.TypeFloat:
		switch s {
		case "Infinity":
			v.Float = math.Inf(1)
		case "-Infinity":
			v.Float = math.Inf(-1)
		default:
			v.Float, err = strconv.ParseFloat(s, 64)
		}
	case lwm2m.TypeBoolean:
		err = json.Unmarshal(raw, &v.Bool)
	case lwm2m.TypeOpaque:
		err = json.Unmarshal(raw, &v.Bytes)
	case lwm2m.TypeTime:
		var t time.Time
		t, err = time.Parse(time.RFC3339, s)
		v.Int = t.Unix()
	case lwm2m.TypeObjlnk:
		v.Link, err = lwm2m.ParseObjLink(s)
	default:
		err = ErrInvalid
	}
	return v, err
}
func encodeValue(v lwm2m.Value) any {
	switch v.Type {
	case lwm2m.TypeString, lwm2m.TypeCorelnk:
		return v.Str
	case lwm2m.TypeInteger:
		if v.Int > 9007199254740991 || v.Int < -9007199254740991 {
			return strconv.FormatInt(v.Int, 10)
		}
		return v.Int
	case lwm2m.TypeUnsigned:
		if v.Uint > 9007199254740991 {
			return strconv.FormatUint(v.Uint, 10)
		}
		return v.Uint
	case lwm2m.TypeFloat:
		if math.IsNaN(v.Float) {
			return "NaN"
		}
		if math.IsInf(v.Float, 1) {
			return "Infinity"
		}
		if math.IsInf(v.Float, -1) {
			return "-Infinity"
		}
		return v.Float
	case lwm2m.TypeBoolean:
		return v.Bool
	case lwm2m.TypeOpaque:
		return v.Bytes
	case lwm2m.TypeTime:
		return time.Unix(v.Int, 0).UTC().Format(time.RFC3339)
	case lwm2m.TypeObjlnk:
		return v.Link.String()
	}
	return nil
}

// current returns an operation, which it ends first if its time is over. Only
// then does it wait for the device.
func (e *Executor) current(tenant, id string) (Operation, error) {
	o, err := e.st.Get(context.Background(), tenant, id)
	if err != nil {
		e.storeFailed("get", deviceKey{tenant: tenant}, err)
		return o, err
	}
	if !e.expired(o) || e.closed() {
		return o, nil
	}
	d := e.lock(deviceKey{tenant, o.Device})
	_, err = e.expireLocked(d, id)
	d.mu.Unlock()
	if err != nil {
		return o, err
	}
	return e.st.Get(context.Background(), tenant, id)
}

func (e *Executor) expired(o Operation) bool {
	return o.Status == Queued && (o.TTLSeconds == 0 || !e.now().Before(o.ExpiresAt))
}

// stopTimer releases queued-only bookkeeping on claim or terminal transition.
func (d *device) stopTimer(id string) {
	delete(d.sessions, id)
	if t := d.timers[id]; t != nil {
		t.Stop()
		delete(d.timers, id)
	}
	// Devices stay known, and most have nothing queued: free the maps.
	if len(d.sessions) == 0 {
		d.sessions = nil
	}
	if len(d.timers) == 0 {
		d.timers = nil
	}
}

// ownLocked notes which registration a reject operation belongs to.
func (d *device) ownLocked(id, registration string) {
	if d.sessions == nil {
		d.sessions = make(map[string]string)
	}
	d.sessions[id] = registration
}
func (e *Executor) expireLocked(d *device, id string) (bool, error) {
	if e.closed() {
		return false, nil
	}
	o, err := e.st.Get(e.ctx, d.tenant, id)
	if err != nil {
		e.storeFailed("get", d.deviceKey, err)
		return false, err
	}
	if !e.expired(o) || o.TTLSeconds == 0 && d.sending == id {
		return false, nil
	}
	if err := e.update(context.Background(), o, Queued, Change{Status: Expired, At: e.now()}); err != nil {
		return false, err
	}
	d.stopTimer(id)
	return true, nil
}

// attributeQuery validates notification attributes before enqueueing them.
func attributeQuery(p lwm2m.Path, values map[string]json.RawMessage) ([]string, error) {
	if len(values) == 0 {
		return nil, ErrInvalid
	}
	query := make([]string, 0, len(values))
	for name, raw := range values {
		if !attr.IsNotification(name) {
			return nil, ErrInvalid
		}
		if string(raw) == "null" {
			query = append(query, name)
			continue
		}
		var number json.Number
		if err := json.Unmarshal(raw, &number); err != nil || len(raw) == 0 || raw[0] == '"' {
			return nil, ErrInvalid
		}
		query = append(query, name+"="+string(number))
	}
	a, err := attr.ParseQuery(strings.Join(query, "&"))
	if err == nil {
		err = attr.Validate(p, lwm2m.TypeNone, a)
	}
	return query, err
}
