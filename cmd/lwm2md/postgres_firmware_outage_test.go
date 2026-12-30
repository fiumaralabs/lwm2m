package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

const outageToken = "lwm_outage_synthetic"

// startFirmwareOutageDaemon also uploads image and returns its artifact ID.
func startFirmwareOutageDaemon(t *testing.T, image []byte, args ...string) (*outageDaemon, string) {
	t.Helper()
	keys := filepath.Join(t.TempDir(), "keys")
	line := fmt.Sprintf("key_outage sha256:%x admin,firmware:write,devices:read", sha256.Sum256([]byte(outageToken)))
	if err := os.WriteFile(keys, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	d := startOutageDaemon(t, append([]string{"-api-keys=" + keys}, args...)...)
	d.client.Timeout = 30 * time.Second
	send := func(method, path, contentType string, body []byte, want int) []byte {
		t.Helper()
		res, err := d.do(method, path, contentType, body)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s %s = %d, %v; want %d: %s", method, path, res.StatusCode, err, want, b)
		}
		return b
	}
	var artifact struct {
		ID string `json:"id"`
	}
	created := send("POST", "/v1/firmware", "application/json", []byte(`{"name":"outage","version":"1"}`), http.StatusCreated)
	if err := json.Unmarshal(created, &artifact); err != nil || artifact.ID == "" {
		t.Fatalf("create firmware: %v", err)
	}
	send("PUT", "/v1/firmware/"+artifact.ID+"/content", "application/octet-stream", image, http.StatusNoContent)
	return d, artifact.ID
}

func (d *outageDaemon) do(method, path, contentType string, body []byte) (*http.Response, error) {
	req, err := http.NewRequest(method, "http://"+d.httpAddr+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+outageToken)
	req.Header.Set("Content-Type", contentType)
	return d.client.Do(req)
}

func pullFirmwareBlock(cc *client.Conn, id string, num int64) (codes.Code, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m := cc.AcquireMessage(ctx)
	defer cc.ReleaseMessage(m)
	m.SetCode(codes.GET)
	m.SetType(message.Confirmable)
	token, err := message.GetToken()
	if err != nil {
		return 0, err
	}
	m.SetToken(token)
	if err := m.SetPath("/fw/" + id); err != nil {
		return 0, err
	}
	block, err := blockwise.EncodeBlockOption(blockwise.SZX1024, num, false)
	if err != nil {
		return 0, err
	}
	m.SetOptionUint32(message.Block2, block)
	res, err := cc.Do(m)
	if err != nil {
		return 0, err
	}
	defer cc.ReleaseMessage(res)
	return res.Code(), nil
}

func TestPostgresOutagesDuringFirmwarePullKeepDaemonRunning(t *testing.T) {
	const blocks = 64
	fwAddr := freeUDPAddr(t)
	d, id := startFirmwareOutageDaemon(t, make([]byte, blocks<<10), "-fw-coap="+fwAddr)
	dial := func() *client.Conn {
		cc, err := udp.Dial(fwAddr, options.WithBlockwise(false, blockwise.SZX1024, time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cc.Close() })
		return cc
	}
	probe := dial()
	if code, err := pullFirmwareBlock(probe, id, 0); err != nil || code != codes.Content {
		t.Fatalf("pull before outages = %v, %v", code, err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		cc := dial()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := int64(0); ; n = (n + 1) % blocks {
				select {
				case <-done:
					return
				default:
					_, _ = pullFirmwareBlock(cc, id, n) // Errors are expected while the database is away.
				}
			}
		}()
	}
	outage := 0
	for ; outage < 20 && d.running(); outage++ {
		time.Sleep(100 * time.Millisecond)
		d.proxy.setDown(true)
		time.Sleep(50 * time.Millisecond)
		d.proxy.setDown(false)
	}
	close(done)
	wg.Wait()
	if !d.running() {
		t.Fatalf("daemon exited by outage %d of a firmware pull", outage)
	}
	var code codes.Code
	var err error
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if code, err = pullFirmwareBlock(probe, id, 0); err == nil && code == codes.Content {
			return
		}
	}
	t.Fatalf("pull after recovery = %v, %v", code, err)
}

func TestPostgresOutageFailsFirmwareDownload(t *testing.T) {
	// Larger than the socket buffers, so the handler is still writing when the
	// database goes away and only the usage write after the body fails.
	image := make([]byte, 32<<20)
	d, id := startFirmwareOutageDaemon(t, image)
	path := "/v1/firmware/" + id + "/content"
	res, err := d.do("GET", path, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("download = %d, want 200", res.StatusCode)
	}
	if _, err := io.ReadFull(res.Body, make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	d.proxy.setDown(true)
	if n, err := io.Copy(io.Discard, res.Body); err == nil {
		t.Fatalf("interrupted download ended cleanly with %d bytes of %d", n+1024, len(image))
	}

	res, err = d.do("GET", path, "", nil)
	if err != nil {
		t.Fatalf("download during outage: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("download during outage = %d, want 503", res.StatusCode)
	}
	if !d.running() {
		t.Fatal("daemon exited during the outage")
	}
}
