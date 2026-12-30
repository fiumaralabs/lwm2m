package memory

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/id"
	"github.com/fiumaralabs/lwm2m/store"
)

// Default caps of the in-memory event log, per tenant.
const (
	DefaultMaxEvents     = 100_000
	DefaultMaxEventBytes = 64 << 20
)

// Events is a tenant-isolated event log. Configure its fields before use.
// Its zero value uses the system clock, seven days of retention and the default caps.
//
// Events leave the log when they pass the retention or when the tenant's log
// exceeds a cap, oldest first. Either way, List requests a reset for a cursor
// older than the last removed event, and a removed event's receipt key can be
// appended again.
type Events struct {
	mu        sync.Mutex
	Clock     func() time.Time
	Retention time.Duration
	// MaxEvents and MaxBytes cap each tenant's log, whichever is reached first.
	// They default to DefaultMaxEvents and DefaultMaxEventBytes when nonpositive.
	// MaxBytes counts payloads plus an estimated overhead per event. The newest
	// event is always kept, even when it exceeds MaxBytes on its own.
	MaxEvents int
	MaxBytes  int
	// Settings is consulted on every append and list when Retention is unset.
	Settings store.Settings
	tenants  map[string]*eventLog
}

// eventLog holds consecutive sequences: items[len(items)-1] is sequence, and
// events removed out of order leave an empty item until the head passes them.
type eventLog struct {
	sequence int64
	low      int64 // Highest removed sequence.
	items    []eventItem
	head     int // Items before head are removed.
	bytes    int
	keys     map[string]int64 // Receipt key to sequence.

	// A custom Clock may move backwards, so expiry order can differ from
	// sequence order. Only then does expiry scan the log, once oldest expires.
	// The system clock can't: its monotonic reading orders events.
	unordered      bool
	oldest, newest time.Time
}

// eventItem packs an event's strings and payload in one allocation:
// ID, type, device, receipt key, data. An empty item was removed.
type eventItem struct {
	at                time.Time
	packed            string
	kind, device, key uint32 // Lengths.
}

const (
	eventIDLen = len("evt_") + 26
	// eventOverhead estimates an item, slice slack and allocator rounding.
	eventOverhead = 160
)

func packEvent(at time.Time, kind, device, key string, data []byte) eventItem {
	var b strings.Builder
	b.Grow(eventIDLen + len(kind) + len(device) + len(key) + len(data))
	b.WriteString(id.New("evt"))
	b.WriteString(kind)
	b.WriteString(device)
	b.WriteString(key)
	b.Write(data)
	return eventItem{at: at, packed: b.String(), kind: uint32(len(kind)), device: uint32(len(device)), key: uint32(len(key))}
}

func (e *eventItem) fields() (kind, device, key, data string) {
	rest := e.packed[eventIDLen:]
	kind, rest = rest[:e.kind], rest[e.kind:]
	device, rest = rest[:e.device], rest[e.device:]
	return kind, device, rest[:e.key], rest[e.key:]
}

// first is the sequence of items[head].
func (l *eventLog) first() int64 { return l.sequence - int64(len(l.items)-l.head) + 1 }

// event returns a copy that doesn't keep the packed item alive.
func (l *eventLog) event(tenant string, i int) store.Event {
	e := &l.items[i]
	kind, device, _, data := e.fields()
	return store.Event{SpecVersion: "1.0", ID: strings.Clone(e.packed[:eventIDLen]), Source: "/tenants/" + tenant, Type: strings.Clone(kind), Time: e.at, Subject: strings.Clone(device), Sequence: fmt.Sprintf("%018d", l.first()+int64(i-l.head)), DataContentType: "application/json", Data: append(json.RawMessage(nil), data...)}
}

// remove releases an event's payload and leaves its item empty.
func (l *eventLog) remove(i int) {
	e := &l.items[i]
	if e.packed == "" {
		return
	}
	if _, _, key, _ := e.fields(); key != "" {
		delete(l.keys, key)
	}
	l.bytes -= len(e.packed) + eventOverhead
	l.low = max(l.low, l.first()+int64(i-l.head))
	*e = eventItem{}
}

func (l *eventLog) dropHead() {
	l.remove(l.head)
	l.head++
	// Moving at most as many items as were dropped keeps this amortized O(1).
	if 2*l.head >= len(l.items) {
		n := copy(l.items, l.items[l.head:])
		clear(l.items[n:])
		l.items, l.head = l.items[:n], 0
	}
}

func (l *eventLog) expire(cutoff time.Time) {
	for l.head < len(l.items) && (l.items[l.head].packed == "" || l.items[l.head].at.Before(cutoff)) {
		l.dropHead()
	}
	if !l.unordered || !l.oldest.Before(cutoff) {
		return
	}
	l.unordered = false
	l.oldest, l.newest = time.Time{}, time.Time{}
	for i := l.head; i < len(l.items); i++ {
		if l.items[i].packed == "" {
			continue
		}
		if l.items[i].at.Before(cutoff) {
			l.remove(i)
			continue
		}
		l.track(l.items[i].at)
	}
}

// track records the time of the next event in sequence order.
func (l *eventLog) track(at time.Time) {
	if l.oldest.IsZero() || at.Before(l.oldest) {
		l.oldest = at
	}
	if at.Before(l.newest) {
		l.unordered = true
	} else {
		l.newest = at
	}
}

func (l *eventLog) append(e eventItem, maxEvents, maxBytes int) {
	l.track(e.at)
	l.sequence++
	l.items = append(l.items, e)
	l.bytes += len(e.packed) + eventOverhead
	if _, _, key, _ := e.fields(); key != "" {
		if l.keys == nil {
			l.keys = make(map[string]int64)
		}
		l.keys[key] = l.sequence
	}
	for n := len(l.items) - l.head; n > 1 && (n > maxEvents || l.bytes > maxBytes); n-- {
		l.dropHead()
	}
}

func (s *Events) now() time.Time {
	if s.Clock != nil {
		return s.Clock().UTC()
	}
	return time.Now().UTC()
}
func (s *Events) retention(tenant string) (time.Duration, error) {
	if s.Retention > 0 {
		return s.Retention, nil
	}
	if s.Settings == nil {
		return 7 * 24 * time.Hour, nil
	}
	v, err := s.Settings.Get(tenant)
	if err != nil {
		return 0, err
	}
	const day = 24 * time.Hour
	if v.Events.RetentionDays > int64((1<<63-1)/day) {
		return 1<<63 - 1, nil
	}
	return time.Duration(v.Events.RetentionDays) * day, nil
}

func matchesEvent(kind, filter string) bool {
	if filter == "" {
		return true
	}
	for _, pattern := range strings.Split(filter, ",") {
		if kind == pattern || strings.HasSuffix(pattern, "*") && strings.HasPrefix(kind, strings.TrimSuffix(pattern, "*")) {
			return true
		}
	}
	return false
}
func (s *Events) List(tenant string, f store.EventFilter) ([]store.Event, bool, error) {
	if f.Limit < 1 || f.After != "" && !store.ValidSequence(f.After) || f.Before != "" && !store.ValidSequence(f.Before) {
		return nil, false, store.ErrEventQuery
	}
	retention, err := s.retention(tenant)
	if err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]store.Event, 0)
	log := s.tenants[tenant]
	if log == nil {
		return result, false, nil
	}
	log.expire(s.now().Add(-retention))
	first := log.first()
	start, end := first, log.sequence+1
	var after int64
	if f.After != "" {
		after, _ = strconv.ParseInt(f.After, 10, 64) // Validated above.
		start = max(start, after+1)
	}
	if f.Before != "" {
		before, _ := strconv.ParseInt(f.Before, 10, 64)
		end = min(end, before)
	}
	for offset := int64(0); offset < end-start; offset++ {
		sequence := start + offset
		if f.Newest {
			sequence = end - 1 - offset
		}
		i := log.head + int(sequence-first)
		if log.items[i].packed == "" {
			continue
		}
		if kind, device, _, _ := log.items[i].fields(); f.Device != "" && device != f.Device || !matchesEvent(kind, f.Type) {
			continue
		}
		result = append(result, log.event(tenant, i))
		if len(result) == f.Limit {
			break
		}
	}
	return result, f.After != "" && after < log.low, nil
}
func (s *Events) Append(tenant, kind, device string, data json.RawMessage) (store.Event, error) {
	e, _, err := s.AppendKeyed(tenant, kind, device, "", data)
	return e, err
}

// AppendKeyed appends at most one retained event per tenant and receipt key.
func (s *Events) AppendKeyed(tenant, kind, device, receiptKey string, data json.RawMessage) (store.Event, bool, error) {
	retention, err := s.retention(tenant)
	if err != nil {
		return store.Event{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	log := s.tenants[tenant]
	if log == nil {
		if s.tenants == nil {
			s.tenants = make(map[string]*eventLog)
		}
		log = &eventLog{}
		s.tenants[tenant] = log
	}
	log.expire(now.Add(-retention))
	if sequence, ok := log.keys[receiptKey]; ok {
		return log.event(tenant, log.head+int(sequence-log.first())), false, nil
	}
	maxEvents, maxBytes := s.MaxEvents, s.MaxBytes
	if maxEvents <= 0 {
		maxEvents = DefaultMaxEvents
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxEventBytes
	}
	log.append(packEvent(now, kind, device, receiptKey, data), maxEvents, maxBytes)
	return log.event(tenant, len(log.items)-1), true, nil
}
