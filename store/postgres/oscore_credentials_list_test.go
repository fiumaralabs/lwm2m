package postgres_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/jackc/pgx/v5"
)

func TestOSCORECredentialsAllWithError(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	credentials := db.OSCORECredentials()
	listing, ok := credentials.(interface {
		AllWithError() ([]store.OSCORECredentialRecord, error)
	})
	if !ok {
		t.Fatal("OSCORE credentials lack AllWithError")
	}
	for i, key := range [][2]string{{"b", "a"}, {"a", "z"}, {"a", "a"}} {
		p := oscore.Params{MasterSecret: []byte{byte(i + 1)}, SenderID: []byte{byte(i + 10)}, RecipientID: []byte{byte(i + 20)}}
		if _, err := credentials.Put(key[0], key[1], p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := listing.AllWithError()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, credentials.All()) {
		t.Fatal("listing differs from All")
	}
	keys := make([][2]string, 0, len(got))
	for _, record := range got {
		keys = append(keys, [2]string{record.Tenant, record.Endpoint})
		if record.Credential.UpdatedAt.IsZero() || record.Credential.UpdatedAt.Location() != time.UTC {
			t.Fatal("timestamp is not UTC")
		}
	}
	if want := [][2]string{{"a", "a"}, {"a", "z"}, {"b", "a"}}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("got %v, want %v", keys, want)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `UPDATE oscore_credentials SET params=$1 WHERE tenant='b' AND endpoint='a'`, []byte("{bad")); err != nil {
		t.Fatal(err)
	}
	if records, err := listing.AllWithError(); err == nil || records != nil {
		t.Fatal("corrupt row must return an error and no partial records")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if records, err := listing.AllWithError(); err == nil || records != nil {
		t.Fatal("closed database must return an error and no records")
	}
}
