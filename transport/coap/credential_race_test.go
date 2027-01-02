package coap_test

import (
	"context"
	"crypto/rand"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	_ "github.com/fiumaralabs/lwm2m/codec/all"
	"github.com/fiumaralabs/lwm2m/model"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

// credentialState is what is known about the credential at one moment. A plain
// message may be accepted only if the device had none at some moment of it.
type credentialState struct {
	present bool // since before the last completed change
	absent  int  // changes that left, or could leave, the device without one
	key     *oscore.Params
	changes int
}

// Messages race with credentials that are added, replaced and removed. None is
// accepted without the credential that the device had during all of it, none
// with a key whose change was complete before it was sent, and no registration
// survives a change (#1079, #1080).
func TestCredentialChangesRaceWithMessages(t *testing.T) {
	for _, kind := range []string{"OSCORE", "PSK"} {
		for _, deletes := range []bool{false, true} {
			name := kind + "/replace"
			if deletes {
				name = kind + "/add, replace and delete"
			}
			t.Run(name, func(t *testing.T) { raceCredentials(t, kind, deletes) })
		}
	}
}

func raceCredentials(t *testing.T, kind string, deletes bool) {
	duration := time.Second
	if v := os.Getenv("LWM2M_CREDENTIAL_RACE"); v != "" {
		var err error
		if duration, err = time.ParseDuration(v); err != nil {
			t.Fatal(err)
		}
	}
	d := &memory.Devices{}
	if _, err := d.Create("default", store.Device{Endpoint: "pump"}); err != nil {
		t.Fatal(err)
	}
	var b *coap.Binding
	security := coap.NewRevokingSecurityStore(d.Security(), func(id string) { b.RevokePSKIdentity(id) })
	models := server.NewModels(model.Default())
	s := server.New(server.Config{Security: security, Schema: models.Schema, RequestTimeout: 5 * time.Second})
	defer s.Close()
	b = coap.New(s)
	defer b.Close()
	live := b.EnableOSCORE()
	d.CredentialCommitBarrier = live
	live.CredentialSnapshot = func(ep string) (oscore.Params, [16]byte, bool, error) {
		return d.OSCORECredentialSnapshot("default", ep)
	}
	contexts := d.OSCORECredentials()
	live.Lookup = func(kid []byte, ep string) (string, oscore.Params, bool, error) {
		if ep != "" && ep != "pump" || ep == "" && string(kid) != "dev" {
			return "", oscore.Params{}, false, nil
		}
		c, ok := contexts.Get("default", "pump")
		return "pump", c.Params, ok, nil
	}
	udp, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), duration+30*time.Second)
	defer cancel()

	var mu sync.Mutex
	var state credentialState
	now := func() credentialState { mu.Lock(); defer mu.Unlock(); return state }
	newKey := func() *oscore.Params {
		p := oscore.Params{MasterSecret: make([]byte, 16), SenderID: []byte("dev"), RecipientID: []byte("srv")}
		_, _ = rand.Read(p.MasterSecret)
		return &p
	}
	// put and remove change the credential as the HTTP APIs do.
	put := func() {
		key := newKey()
		mu.Lock()
		state.key = nil // neither key is certain during the change
		mu.Unlock()
		if kind == "PSK" {
			if err := security.Put(server.SecurityInfo{Endpoint: "pump", PSKIdentity: "pump", PSKKey: key.MasterSecret}); err != nil {
				t.Error(err)
			}
		} else {
			if _, err := contexts.Put("default", "pump", key.Reverse()); err != nil {
				t.Error(err)
			}
			live.Remove("pump")
		}
		s.RemoveRegistration("pump")
		mu.Lock()
		state.present, state.key = true, key
		state.changes++
		mu.Unlock()
	}
	remove := func() {
		mu.Lock()
		state.present, state.key = false, nil
		state.absent++
		mu.Unlock()
		if kind == "PSK" {
			if _, _, err := security.Remove("pump"); err != nil {
				t.Error(err)
			}
		} else {
			contexts.Delete("default", "pump")
			live.Remove("pump")
		}
		s.RemoveRegistration("pump")
		mu.Lock()
		state.changes++
		mu.Unlock()
	}

	nodes := []lwm2m.Node{{Path: lwm2m.MustParsePath("/3/0/9"), Value: lwm2m.Integer(1)}}
	var sent, allowed, wrong, protected, stale atomic.Int64
	stop := make(chan struct{})
	running := func() bool {
		select {
		case <-stop:
			return false
		default:
			return true
		}
	}
	var wg sync.WaitGroup
	if !deletes {
		// A registration from before the first credential.
		c := testclient.New(testclient.Config{Endpoint: "pump"})
		c.Set(nodes[0].Path, nodes[0].Value)
		if err := c.Dial(udp.String()); err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if r, err := c.Register(ctx); err != nil || server.CodeString(r.Code) != "2.01" {
			t.Fatal(r, err)
		}
		put()
	}
	for range 4 {
		c := testclient.New(testclient.Config{Endpoint: "pump"})
		c.Set(nodes[0].Path, nodes[0].Value)
		if err := c.Dial(udp.String()); err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		wg.Go(func() {
			for i := 0; running(); i++ {
				before := now()
				var r *testclient.Response
				var err error
				switch i % 4 {
				case 0:
					r, err = c.Register(ctx)
				case 1, 2:
					r, err = c.Send(ctx, nodes, lwm2m.FormatSenMLJSON)
				case 3:
					if r, err = c.Update(ctx, nil, nil); i%8 == 7 {
						r, err = c.Deregister(ctx)
					}
				}
				after := now()
				if err != nil {
					t.Errorf("plain message: %v", err)
					return
				}
				sent.Add(1)
				if r.Code >= 128 {
					continue
				}
				allowed.Add(1)
				if before.present && after.present && before.absent == after.absent {
					wrong.Add(1)
				}
			}
		})
	}
	if kind == "OSCORE" {
		for range 2 {
			wg.Go(func() {
				for running() {
					before := now()
					if before.key == nil {
						time.Sleep(100 * time.Microsecond)
						continue
					}
					octx, err := oscore.New(*before.key)
					if err != nil {
						t.Error(err)
						return
					}
					c := testclient.NewOSCORE(testclient.Config{Endpoint: "pump"}, octx)
					if err := c.Dial(udp.String()); err != nil {
						t.Error(err)
						return
					}
					for range 4 {
						start := now()
						reqCtx, done := context.WithTimeout(ctx, 2*time.Second)
						r, err := c.Register(reqCtx)
						done()
						if err != nil || r.Code >= 128 {
							break // refused, or its key was replaced before the answer
						}
						protected.Add(1)
						if start.key != nil && start.key != before.key {
							stale.Add(1)
						}
					}
					_ = c.Close()
				}
			})
		}
	}
	end := time.Now().Add(duration)
	for i := 0; time.Now().Before(end); i++ {
		if deletes && i%3 == 2 {
			remove()
		} else {
			put()
		}
		pause := time.Duration(i%4) * 200 * time.Microsecond
		if i%16 == 0 {
			pause = 20 * time.Millisecond // long enough to register with OSCORE
		}
		time.Sleep(pause)
	}
	put()
	close(stop)
	wg.Wait()
	put()
	if reg, ok := s.Store().ByEndpoint("pump"); ok {
		t.Errorf("a registration survived the last change: %+v", reg.Identity)
	}
	t.Logf("%d changes, %d plain messages, %d of them accepted, %d protected Registers accepted", now().changes, sent.Load(), allowed.Load(), protected.Load())
	if wrong.Load() != 0 || stale.Load() != 0 {
		t.Errorf("accepted: %d plain messages with the credential there all the time, %d Registers with a replaced key", wrong.Load(), stale.Load())
	}
}
