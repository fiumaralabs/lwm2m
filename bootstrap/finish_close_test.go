package bootstrap

import (
	"context"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/options"
	udpclient "github.com/plgd-dev/go-coap/v3/udp/client"
)

func TestFinishResponseBeforeDTLSClose(t *testing.T) {
	h := newHarness(t)
	const ep = "close-after-finish"
	if err := h.sec.Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: []byte(bsKey)}); err != nil {
		t.Fatal(err)
	}
	h.put(ep, c1("coaps://127.0.0.1:5684", "dm", bsKey))
	sent := make(chan error, 1)
	router := mux.NewRouter()
	router.DefaultHandle(mux.HandlerFunc(func(w mux.ResponseWriter, m *mux.Message) {
		path, _ := m.Options().Path()
		if m.Code() != codes.POST || (path != "bs" && path != "/bs") {
			_ = w.SetResponse(codes.Changed, message.TextPlain, nil)
			return
		}
		cc := w.Conn().(*udpclient.Conn)
		resp := cc.AcquireMessage(context.Background())
		resp.SetType(message.Acknowledgement)
		resp.SetCode(codes.Changed)
		resp.SetMessageID(m.MessageID())
		resp.SetToken(m.Token())
		err := cc.Session().WriteMessage(resp)
		cc.ReleaseMessage(resp)
		if err == nil {
			err = cc.Close()
		}
		sent <- err
	}))
	cc, err := dtlscoap.Dial(h.dtls, testclient.PSKConfig(ep, []byte(bsKey)), options.WithMux(router))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	req := cc.AcquireMessage(h.ctx)
	req.SetCode(codes.POST)
	req.SetType(message.Confirmable)
	if err := req.SetPath("/bs"); err != nil {
		t.Fatal(err)
	}
	req.AddQuery("ep=" + ep)
	token, err := message.GetToken()
	if err != nil {
		t.Fatal(err)
	}
	req.SetToken(token)
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Code() != codes.Changed {
		t.Fatalf("bootstrap request: %v", resp.Code())
	}
	cc.ReleaseMessage(resp)
	select {
	case err := <-sent:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("finish not sent")
	}
	result := h.result()
	if result.Err != nil {
		t.Fatalf("finish response sent before close, result: %+v", result)
	}
	if len(result.Steps) == 0 || result.Steps[len(result.Steps)-1].Result != codes.Changed {
		t.Fatalf("missing finish response: %+v", result.Steps)
	}
}
