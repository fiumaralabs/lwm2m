package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestDaemonFirmwareCoAPBlock2(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	const token = "lwm_test_secret"
	key := filepath.Join(dir, "keys")
	if err := os.WriteFile(key, []byte(fmt.Sprintf("key_test sha256:%x platform,admin,firmware:write,devices:read", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	fwdir := filepath.Join(dir, "files")
	if err := os.Mkdir(fwdir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fwdir, "operator.bin"), []byte("operator file"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"memory", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			httpAddr := ln.Addr().String()
			ln.Close()
			pl, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			coapAddr := pl.LocalAddr().String()
			pl.Close()
			store := "memory"
			fwdir := fwdir
			if mode == "memory" {
				fwdir = ""
			}
			if mode == "sqlite" {
				store = "sqlite:" + filepath.Join(dir, "firmware.db")
			}
			client := &http.Client{Timeout: time.Second}
			defer client.CloseIdleConnections()
			start := func() *exec.Cmd {
				t.Helper()
				cmd := exec.Command(binary, "-store="+store, "-http="+httpAddr, "-api-keys="+key, "-coap=", "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=", "-fw-dir="+fwdir, "-fw-coap="+coapAddr, "-fw-coaps=")
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if cmd.ProcessState == nil {
						_ = cmd.Process.Kill()
						_ = cmd.Wait()
					}
				})
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					r, err := client.Get("http://" + httpAddr + "/readyz")
					if err == nil {
						r.Body.Close()
						if r.StatusCode == 200 {
							return cmd
						}
					}
					time.Sleep(20 * time.Millisecond)
				}
				t.Fatal("daemon not ready")
				return nil
			}
			request := func(method, path, body, contentType string, want int) []byte {
				t.Helper()
				req, err := http.NewRequest(method, "http://"+httpAddr+path, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", contentType)
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				b, err := io.ReadAll(res.Body)
				if err != nil {
					t.Fatal(err)
				}
				if res.StatusCode != want {
					t.Fatalf("%s %s: %d want %d: %s", method, path, res.StatusCode, want, b)
				}
				return b
			}
			cmd := start()
			var artifact struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(request("POST", "/v1/firmware", `{"name":"pump","version":"1"}`, "application/json", 201), &artifact); err != nil || artifact.ID == "" {
				t.Fatalf("create: %v", err)
			}
			image := bytes.Repeat([]byte("firmware image"), 200)
			request("PUT", "/v1/firmware/"+artifact.ID+"/content", string(image), "application/octet-stream", 204)
			if mode == "sqlite" {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				start()
			}
			var listing struct {
				Items []struct {
					ID   string            `json:"id"`
					URIs map[string]string `json:"uris"`
				} `json:"items"`
			}
			if err := json.Unmarshal(request("GET", "/v1/firmware", "", "", 200), &listing); err != nil || len(listing.Items) != 1 {
				t.Fatalf("list firmware: %v %+v", err, listing)
			}
			u, err := url.Parse(listing.Items[0].URIs["coap"])
			if err != nil || u.Scheme != "coap" || u.Host != coapAddr || u.Path != "/fw/"+artifact.ID {
				t.Fatalf("bad firmware URI: %v %v", u, err)
			}
			cc, err := udp.Dial(u.Host, options.WithBlockwise(false, blockwise.SZX1024, time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			defer cc.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			get := func(path string, num int64) (codes.Code, []byte, bool) {
				t.Helper()
				m := cc.AcquireMessage(ctx)
				m.SetCode(codes.GET)
				m.SetType(message.Confirmable)
				tok, _ := message.GetToken()
				m.SetToken(tok)
				_ = m.SetPath(path)
				b, _ := blockwise.EncodeBlockOption(blockwise.SZX256, num, false)
				m.SetOptionUint32(message.Block2, b)
				r, err := cc.Do(m)
				if err != nil {
					t.Fatal(err)
				}
				defer cc.ReleaseMessage(r)
				data, err := r.ReadBody()
				if err != nil {
					t.Fatal(err)
				}
				var more bool
				if b, err := r.Options().GetUint32(message.Block2); err == nil {
					_, n, m, err := blockwise.DecodeBlockOption(b)
					if err != nil || n != num {
						t.Fatalf("bad block %d: %v", n, err)
					}
					more = m
				}
				return r.Code(), data, more
			}
			code, data, _ := get("/operator.bin", 0)
			if mode == "sqlite" && (code != codes.Content || string(data) != "operator file") {
				t.Fatalf("operator file: %v %q", code, data)
			}
			code, _, _ = get("/fw/unknown", 0)
			if code != codes.NotFound {
				t.Fatalf("unknown: %v", code)
			}
			var got []byte
			for n := int64(0); ; n++ {
				code, data, more := get(u.Path, n)
				if code != codes.Content {
					t.Fatalf("block %d: %v", n, code)
				}
				got = append(got, data...)
				if !more {
					break
				}
			}
			if !bytes.Equal(got, image) {
				t.Fatalf("image mismatch: got %d want %d", len(got), len(image))
			}
			var usage struct {
				Daily map[string]struct {
					Bytes int64 `json:"firmwareBytesDelivered"`
				} `json:"daily"`
			}
			if err := json.Unmarshal(request("GET", "/v1/tenants/default/usage", "", "", 200), &usage); err != nil {
				t.Fatal(err)
			}
			if got := usage.Daily[time.Now().UTC().Format(time.DateOnly)].Bytes; got != int64(len(image)) {
				t.Fatalf("metered %d bytes, want %d", got, len(image))
			}
		})
	}
}
