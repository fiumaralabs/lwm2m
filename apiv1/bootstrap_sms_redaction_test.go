package apiv1

import (
	"strings"
	"testing"
)

func TestBootstrapGETRedactsSMSKeys(t *testing.T) {
	keys := deviceKeys()
	c := keys.entries["test"]
	c.scopes += "bootstrap:write,"
	keys.entries["test"] = c
	h := New(Options{Keys: keys})
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"sms"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	body := `{"servers":[{"shortServerId":1,"security":{"smsBindingKeyParam":[12,34],"smsBindingKeySecret":[56,78],"serverSmsNumber":"+123"}}]}`
	if w := deviceRequest(h, "PUT", "/v1/devices/sms/bootstrap", body); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	w := deviceRequest(h, "GET", "/v1/devices/sms/bootstrap", "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, key := range []string{"smsBindingKeyParam", "smsBindingKeySecret"} {
		if strings.Contains(w.Body.String(), key) {
			t.Errorf("GET exposed %s: %s", key, w.Body.String())
		}
	}
	if !strings.Contains(w.Body.String(), "+123") {
		t.Errorf("GET lost non-secret field: %s", w.Body.String())
	}
}
