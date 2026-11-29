package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/security/est"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/udp"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

func TestESTDaemonEnrolment(t *testing.T) {
	dir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(dir, "devices.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ca, err := est.NewTestCA("tenant issuer")
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(ca.Key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := apiv1.ESTConfig{Enabled: true, Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})), PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})), ValidityDays: 30, Selector: "env=prod"}
	db.ESTConfigs().Put("default", cfg)
	_, err = db.Create("default", store.Device{Endpoint: "pump", Labels: map[string]string{"env": "prod"}})
	if err != nil {
		t.Fatal(err)
	}
	psk := []byte("0123456789abcdef")
	if err = db.Security().Put(server.SecurityInfo{Endpoint: "pump", PSKIdentity: "pump-id", PSKKey: psk}); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	free := func() string {
		p, e := net.ListenPacket("udp", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		defer p.Close()
		return p.LocalAddr().String()
	}
	secure, plain := free(), free()
	cmd := exec.Command(binary, "-store", "sqlite:"+filepath.Join(dir, "devices.db"), "-http=", "-coap="+plain, "-coaps="+secure, "-bs-coap=", "-bs-coaps=", "-bs-http=")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	time.Sleep(300 * time.Millisecond)
	cc, err := dtlscoap.Dial(secure, testclient.PSKConfig("pump-id", psk))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	udpClient, err := udp.Dial(plain)
	if err != nil {
		t.Fatal(err)
	}
	defer udpClient.Close()
	do := func(c *client.Conn, code codes.Code, path string, body []byte) (codes.Code, []byte) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		m := c.AcquireMessage(ctx)
		m.SetCode(code)
		m.SetType(message.Confirmable)
		if err := m.SetPath(path); err != nil {
			t.Fatal(err)
		}
		tok, _ := message.GetToken()
		m.SetToken(tok)
		m.SetAccept(message.MediaType(est.FormatPKIXCert))
		if body != nil {
			m.SetContentFormat(message.MediaType(est.FormatPKCS10))
			m.SetBody(bytes.NewReader(body))
		}
		r, err := c.Do(m)
		if err != nil {
			t.Fatal(err)
		}
		defer c.ReleaseMessage(r)
		var b []byte
		if r.Body() != nil {
			b, _ = io.ReadAll(r.Body())
		}
		return r.Code(), b
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "pump"}}, priv)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("issuer over DTLS", func(t *testing.T) {
		code, b := do(cc, codes.GET, est.Root+"/crts", nil)
		if code != codes.Content || !bytes.Equal(b, ca.Cert.Raw) {
			t.Errorf("crts code=%v want Content and issuer", code)
		}
	})
	t.Run("enrol and validity", func(t *testing.T) {
		before := time.Now()
		code, b := do(cc, codes.POST, est.Root+"/sen", csr)
		if code != codes.Changed {
			t.Errorf("sen code=%v want Changed", code)
			return
		}
		cert, e := x509.ParseCertificate(b)
		if e != nil {
			t.Fatal(e)
		}
		if e = cert.CheckSignatureFrom(ca.Cert); e != nil {
			t.Error(e)
		}
		code, b = do(cc, codes.POST, est.Root+"/sen", csr)
		if code != codes.Changed {
			t.Fatalf("second enrol: %v", code)
		}
		second, e := x509.ParseCertificate(b)
		if e != nil {
			t.Fatal(e)
		}
		if cert.SerialNumber.Cmp(second.SerialNumber) == 0 {
			t.Error("issuer reused serial across requests")
		}
		if cert.NotAfter.Before(before.Add(30*24*time.Hour-time.Minute)) || cert.NotAfter.After(time.Now().Add(30*24*time.Hour+time.Minute)) {
			t.Errorf("validity %s", cert.NotAfter)
		}
	})
	t.Run("plaintext absent", func(t *testing.T) {
		for _, p := range []string{est.Root + "/crts", est.Root + "/sen"} {
			code, _ := do(udpClient, codes.GET, p, nil)
			if code != codes.NotFound {
				t.Errorf("%s: %v", p, code)
			}
		}
	})
	t.Run("selector change", func(t *testing.T) {
		cfg.Selector = "env=dev"
		db.ESTConfigs().Put("default", cfg)
		code, _ := do(cc, codes.POST, est.Root+"/sen", csr)
		if code != codes.Forbidden {
			t.Errorf("sen code=%v want Forbidden", code)
		}
	})
	t.Run("disabled change", func(t *testing.T) {
		cfg.Enabled = false
		cfg.Selector = "env=prod"
		db.ESTConfigs().Put("default", cfg)
		code, _ := do(cc, codes.POST, est.Root+"/sen", csr)
		if code != codes.Forbidden {
			t.Errorf("disabled config: got %v, want Forbidden", code)
		}
	})
}
