package est_test

import (
	"crypto/x509"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/est"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestReenrollmentRejectsExpiredCertificate(t *testing.T) {
	ca, err := est.NewTestCA("issuer")
	if err != nil {
		t.Fatal(err)
	}
	ca.Now = func() time.Time { return time.Now().Add(-30 * time.Minute) }
	ca.Validity = time.Minute
	k := key(t)
	req, err := x509.ParseCertificateRequest(csr(t, k, "pump"))
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.Issue(req)
	if err != nil {
		t.Fatal(err)
	}
	f := uint16(est.FormatPKCS10)
	s := est.Server{CA: ca}
	got := s.Handle(est.Identity{Cert: cert}, est.Request{Code: codes.POST, Path: est.Root + "/sren", Format: &f, Payload: csr(t, key(t), "pump")})
	if got.Code != codes.Forbidden {
		t.Fatalf("expired certificate: got %v, want Forbidden", got.Code)
	}
}
