package postgres_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/jackc/pgx/v5"
)

func TestESTRotationAtomicRollback(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	anchors := db.Devices().TrustAnchors(0)
	rotator, ok := anchors.(apiv1.ESTIssuerRotator)
	if !ok {
		t.Fatal("trust anchors lack atomic EST rotation")
	}
	makePair := func(id string) (apiv1.ESTConfig, apiv1.TrustAnchor) {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
		der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		encoded := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
		sum := sha256.Sum256(der)
		return apiv1.ESTConfig{Certificate: encoded, ValidityDays: 30}, apiv1.TrustAnchor{ID: id, PEM: encoded, Certificates: []apiv1.TrustAnchorCertificate{{Fingerprint: fmt.Sprintf("%x", sum)}}}
	}
	c1, a1 := makePair("first")
	existed, err := rotator.PutConfigRotatingIssuerAnchor("tenant", c1, a1)
	if err != nil || existed {
		t.Fatalf("initial rotation: existed=%v err=%v", existed, err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	_, err = conn.Exec(context.Background(), `CREATE FUNCTION reject_est_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected failure'; END $$; CREATE TRIGGER reject_est BEFORE UPDATE ON est_configs FOR EACH ROW EXECUTE FUNCTION reject_est_update()`)
	if err != nil {
		t.Fatal(err)
	}
	c2, a2 := makePair("second")
	if _, err := rotator.PutConfigRotatingIssuerAnchor("tenant", c2, a2); err == nil {
		t.Fatal("expected injected failure")
	}
	got, ok := db.ESTConfigs().Get("tenant")
	if !ok || got.Certificate != c1.Certificate {
		t.Fatal("config changed after failed rotation")
	}
	list := anchors.List("tenant")
	if len(list) != 1 || list[0].ID != a1.ID || !list[0].ESTIssuer {
		t.Fatalf("anchors changed after failed rotation: %+v", list)
	}
}
