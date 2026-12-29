package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestPostgresAdditionalStoresRestart(t *testing.T) {
	dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN not set")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	const token = "lwm_pg_additional_synthetic"
	keys := filepath.Join(dir, "keys")
	if err := os.WriteFile(keys, []byte(fmt.Sprintf("key_pg sha256:%x admin,devices:read,devices:write,credentials:write,bootstrap:write,firmware:write", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	addr := func(network string) string {
		t.Helper()
		if network == "udp" {
			l, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			return l.LocalAddr().String()
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	apiAddr, bsHTTP, bsCoAP, coapAddr, fwAddr := addr("tcp"), addr("tcp"), addr("udp"), addr("udp"), addr("udp")
	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command(binary, "-store=postgres:"+dsn, "-http="+apiAddr, "-api-keys="+keys, "-coap="+coapAddr, "-coaps=", "-bs-coap="+bsCoAP, "-bs-coaps=", "-bs-http="+bsHTTP, "-fw-coap="+fwAddr)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
			r, err := client.Get("http://" + apiAddr + "/readyz")
			if err == nil {
				r.Body.Close()
				if r.StatusCode == 200 {
					return cmd
				}
			}
		}
		t.Fatal("daemon did not become ready; logs withheld to protect DSN")
		return nil
	}
	request := func(address, method, route, body, contentType string, want int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+address+route, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", contentType)
		r, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		if err != nil || r.StatusCode != want {
			t.Fatalf("%s %s: status=%d, want=%d, body=%s, err=%v", method, route, r.StatusCode, want, b, err)
		}
		return b
	}
	jsonReq := func(address, method, route, body string, want int) []byte {
		return request(address, method, route, body, "application/json", want)
	}
	endpoint := fmt.Sprintf("pg-extra-%d", time.Now().UnixNano())
	device := "/v1/devices/" + endpoint
	recipient := make([]byte, 4)
	if _, err := rand.Read(recipient); err != nil {
		t.Fatal(err)
	}
	cmd := start()
	jsonReq(apiAddr, "POST", "/v1/devices", fmt.Sprintf(`{"endpoint":%q}`, endpoint), 201)
	jsonReq(apiAddr, "PUT", device+"/bootstrap/credentials", fmt.Sprintf(`{"psk":{"identity":%q,"key":"hex:000102030405060708090a0b0c0d0e0f"}}`, endpoint), 201)
	jsonReq(apiAddr, "PUT", device+"/credentials", fmt.Sprintf(`{"oscore":{"masterSecret":"hex:30313233343536373839616263646566","senderId":"hex:01","recipientId":"hex:%x","masterSalt":"hex:%x"}}`, recipient, recipient), 201)
	bootstrapCred := jsonReq(apiAddr, "GET", device+"/bootstrap/credentials", "", 200)
	oscoreCred := jsonReq(apiAddr, "GET", device+"/credentials", "", 200)
	var firmware struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(jsonReq(apiAddr, "POST", "/v1/firmware", `{"name":"pg-extra","version":"1"}`, 201), &firmware); err != nil || firmware.ID == "" {
		t.Fatalf("firmware creation: %v", err)
	}
	request(apiAddr, "PUT", "/v1/firmware/"+firmware.ID+"/content", "test image", "application/octet-stream", 204)
	fwBefore := jsonReq(apiAddr, "GET", "/v1/firmware/"+firmware.ID, "", 200)
	config := `{"servers":{"0":{"shortId":1,"lifetime":86400,"binding":"U"}},"security":{"0":{"uri":"coap://example.com","securityMode":"NO_SEC","serverId":1}}}`
	jsonReq(bsHTTP, "POST", "/api/bootstrap/"+endpoint, config, 200)
	c := testclient.NewBootstrap(testclient.Config{Endpoint: endpoint})
	defer c.Close()
	if err := c.Dial(bsCoAP); err != nil {
		t.Fatal(err)
	}
	bootstrap := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		r, err := c.BootstrapRequest(ctx, c.BootstrapQuery(nil))
		if err != nil || r.Code != codes.Changed {
			t.Fatalf("bootstrap: %v %v", r, err)
		}
		if _, err = c.WaitFinish(ctx); err != nil {
			t.Fatal(err)
		}
	}
	bootstrap()
	list := func() []apiv1.BootstrapSession {
		t.Helper()
		var page struct {
			Items []apiv1.BootstrapSession `json:"items"`
		}
		if err := json.Unmarshal(jsonReq(apiAddr, "GET", device+"/bootstrap/sessions", "", 200), &page); err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	var sessions []apiv1.BootstrapSession
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		sessions = list()
		if len(sessions) > 0 {
			break
		}
	}
	if len(sessions) != 1 || sessions[0].Status != "succeeded" {
		t.Fatalf("bootstrap session not recorded: %+v", sessions)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	start()
	if got := jsonReq(apiAddr, "GET", device+"/bootstrap/credentials", "", 200); !reflect.DeepEqual(got, bootstrapCred) {
		t.Fatal("bootstrap credentials changed on restart")
	}
	if got := jsonReq(apiAddr, "GET", device+"/credentials", "", 200); !reflect.DeepEqual(got, oscoreCred) {
		t.Fatal("OSCORE credentials changed on restart")
	}
	if got := jsonReq(apiAddr, "GET", "/v1/firmware/"+firmware.ID, "", 200); !reflect.DeepEqual(got, fwBefore) {
		t.Fatal("firmware changed on restart")
	}
	if got := list(); !reflect.DeepEqual(got, sessions) {
		t.Fatalf("sessions changed on restart: %+v", got)
	}
	bootstrap()
	firmwareClient, err := udp.Dial(fwAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer firmwareClient.Close()
	fwCtx, fwCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer fwCancel()
	fwResponse, err := firmwareClient.Get(fwCtx, "/fw/"+firmware.ID)
	if err != nil {
		t.Fatal(err)
	}
	fwBody, err := fwResponse.ReadBody()
	if err != nil || fwResponse.Code() != codes.Content || string(fwBody) != "test image" {
		t.Fatalf("firmware content after restart: code=%v body=%q error=%v", fwResponse.Code(), fwBody, err)
	}
	oscoreContext, err := oscore.New(oscore.Params{MasterSecret: []byte("0123456789abcdef"), MasterSalt: recipient, SenderID: recipient, RecipientID: []byte{1}})
	if err != nil {
		t.Fatal(err)
	}
	protected := testclient.NewOSCORE(testclient.Config{Endpoint: endpoint}, oscoreContext)
	defer protected.Close()
	if err := protected.Dial(coapAddr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := protected.Register(ctx)
	if err != nil || result.Code != codes.Created {
		t.Fatalf("OSCORE registration after restart: %v %v", result, err)
	}
}
