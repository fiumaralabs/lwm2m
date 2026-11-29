package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"net"
	"os"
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
	_, err = db.Create("default", store.Device{Endpoint: "cert-pump", Labels: map[string]string{"env": "prod"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Security().Put(server.SecurityInfo{Endpoint: "cert-pump", PSKIdentity: "cert-pump-id", PSKKey: psk}); err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverCSR, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "server"}, DNSNames: []string{"server.test"}}, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	parsedServerCSR, err := x509.ParseCertificateRequest(serverCSR)
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := ca.Issue(parsedServerCSR)
	if err != nil {
		t.Fatal(err)
	}
	serverKeyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := filepath.Join(dir, "server.pem"), filepath.Join(dir, "server-key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCert.Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: serverKeyDER}), 0600); err != nil {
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
	cmd := exec.Command(binary, "-store", "sqlite:"+filepath.Join(dir, "devices.db"), "-http=", "-coap="+plain, "-coaps="+secure, "-bs-coap=", "-bs-coaps=", "-bs-http=", "-server-certificate="+certPath, "-server-key="+keyPath)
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
	t.Run("certificate re-enrolment", func(t *testing.T) {
		key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		request, e := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "cert-pump"}}, key)
		if e != nil {
			t.Fatal(e)
		}
		enrolConn, e := dtlscoap.Dial(secure, testclient.PSKConfig("cert-pump-id", psk))
		if e != nil {
			t.Fatal(e)
		}
		code, issuedDER := do(enrolConn, codes.POST, est.Root+"/sen", request)
		enrolConn.Close()
		if code != codes.Changed {
			t.Fatalf("initial enrolment: %v", code)
		}
		issued, e := x509.ParseCertificate(issuedDER)
		if e != nil {
			t.Fatal(e)
		}
		if e = db.Security().Put(server.SecurityInfo{Endpoint: "cert-pump", X509: true}); e != nil {
			t.Fatal(e)
		}
		roots := x509.NewCertPool()
		roots.AddCert(ca.Cert)
		conn, e := dtlscoap.Dial(secure, testclient.X509Config(tls.Certificate{Certificate: [][]byte{issued.Raw}, PrivateKey: key}, roots, "server.test"))
		if e != nil {
			t.Fatal(e)
		}
		defer conn.Close()
		code, body := do(conn, codes.POST, est.Root+"/sren", request)
		if code != codes.Changed {
			t.Fatalf("sren: %v", code)
		}
		cert, e := x509.ParseCertificate(body)
		if e != nil {
			t.Fatal(e)
		}
		if e = cert.CheckSignatureFrom(ca.Cert); e != nil {
			t.Fatal(e)
		}
		other, e := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "other"}}, key)
		if e != nil {
			t.Fatal(e)
		}
		code, _ = do(conn, codes.POST, est.Root+"/sren", other)
		if code != codes.Forbidden {
			t.Fatalf("other endpoint: %v", code)
		}
		rotated, e := est.NewTestCA("rotated issuer")
		if e != nil {
			t.Fatal(e)
		}
		rotatedKey, e := x509.MarshalPKCS8PrivateKey(rotated.Key)
		if e != nil {
			t.Fatal(e)
		}
		original := cfg
		cfg.Certificate = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rotated.Cert.Raw}))
		cfg.PrivateKey = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: rotatedKey}))
		db.ESTConfigs().Put("default", cfg)
		defer func() { cfg = original; db.ESTConfigs().Put("default", cfg) }()
		code, _ = do(conn, codes.POST, est.Root+"/sren", request)
		if code != codes.Forbidden {
			t.Fatalf("old issuer after rotation: %v", code)
		}
		parsed, e := x509.ParseCertificateRequest(request)
		if e != nil {
			t.Fatal(e)
		}
		newCert, e := rotated.Issue(parsed)
		if e != nil {
			t.Fatal(e)
		}
		newConn, e := dtlscoap.Dial(secure, testclient.X509Config(tls.Certificate{Certificate: [][]byte{newCert.Raw}, PrivateKey: key}, roots, "server.test"))
		if e != nil {
			t.Fatal(e)
		}
		defer newConn.Close()
		code, _ = do(newConn, codes.POST, est.Root+"/sren", request)
		if code != codes.Changed {
			t.Fatalf("new issuer: %v", code)
		}
	})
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
		for _, p := range []string{est.Root + "/crts", est.Root + "/sen", est.Root + "/sren"} {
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
