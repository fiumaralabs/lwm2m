package leshanapi

import (
	"net/http"
	"testing"

	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestSecurityDeleteEvictsRegistration(t *testing.T) {
	e := newEnv(t, nil)
	ch := sseEvents(t, e, "/event")
	must(t)(e.l.createPSKDevice("secure", "abcdefghijklmnop"))
	e.device(testclient.Config{Endpoint: "secure", PSKIdentity: "secure", PSKKey: []byte("abcdefghijklmnop"), CID: true})
	nextSSE(t, ch, "REGISTRATION")

	code, _ := e.raw(http.MethodDelete, "/security/clients/secure", "")
	eq(t, "delete status", code, http.StatusOK)
	code, body := e.raw(http.MethodGet, "/clients/secure", "")
	eq(t, "deleted registration status", code, http.StatusBadRequest)
	eq(t, "deleted registration message", body, "No registered client with id 'secure'")
	eq(t, "deregistration event", nextSSE(t, ch, "DEREGISTRATION").(map[string]any)["endpoint"], "secure")
}

func TestSecurityDeleteUnknownPreservesRegistration(t *testing.T) {
	e := newEnv(t, nil)
	e.device(testclient.Config{Endpoint: "no-credentials"})
	code, body := e.raw(http.MethodDelete, "/security/clients/no-credentials", "")
	eq(t, "delete status", code, http.StatusOK)
	golden(t, "unknown credential", body, `{"message":"not_found"}`)
	code, _ = e.raw(http.MethodGet, "/clients/no-credentials", "")
	eq(t, "registration preserved", code, http.StatusOK)
}
