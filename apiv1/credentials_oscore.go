package apiv1

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"

	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/fiumaralabs/lwm2m/store"
	"strings"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
)

// decodeOSCORECredential validates parameters using the OSCORE implementation.
func decodeOSCORECredential(raw json.RawMessage) (oscore.Params, error) {
	var in struct {
		MasterSecret string `json:"masterSecret"`
		MasterSalt   string `json:"masterSalt"`
		SenderID     string `json:"senderId"`
		RecipientID  string `json:"recipientId"`
		IDContext    string `json:"idContext"`
		AEAD         int    `json:"aeadAlgorithm"`
		HMAC         int    `json:"hmacAlgorithm"`
	}
	var p oscore.Params
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if string(raw) == "null" || decoder.Decode(&in) != nil {
		return p, errors.New("invalid OSCORE parameters")
	}
	decode := func(s string) ([]byte, error) {
		if s == "" {
			return nil, nil
		}
		if strings.HasPrefix(s, "hex:") {
			return hex.DecodeString(strings.TrimPrefix(s, "hex:"))
		}
		if strings.HasPrefix(s, "base64:") {
			return base64.StdEncoding.DecodeString(strings.TrimPrefix(s, "base64:"))
		}
		return nil, errors.New("invalid binary encoding")
	}
	var err error
	if p.MasterSecret, err = decode(in.MasterSecret); err != nil {
		return p, err
	}
	if p.MasterSalt, err = decode(in.MasterSalt); err != nil {
		return p, err
	}
	if p.SenderID, err = decode(in.SenderID); err != nil {
		return p, err
	}
	if p.RecipientID, err = decode(in.RecipientID); err != nil {
		return p, err
	}
	if p.IDContext, err = decode(in.IDContext); err != nil {
		return p, err
	}
	if bytes.Equal(p.SenderID, p.RecipientID) {
		return p, store.ErrEqualOSCOREIDs
	}
	p.AEAD, p.HKDF = in.AEAD, in.HMAC
	_, err = oscore.New(p)
	return p, err
}

func (o Options) serveOSCORECredentials(w http.ResponseWriter, r *http.Request, tenant, ep string, contexts store.OSCORECredentials) bool {
	c, exists, err := store.GetOSCORECredential(contexts, tenant, ep)
	if err != nil {
		WriteProblem(w, 500, "internal_error", "Cannot get credential")
		return true
	}
	switch r.Method {
	case http.MethodGet:
		if !exists {
			return false
		}
		info, ok, err := server.CheckedSecurity(o.Server.Security()).ByEndpointChecked(ep)
		if err != nil {
			WriteProblem(w, 500, "internal_error", "Cannot get credential")
			return true
		}
		if ok && info.PSKIdentity != "" {
			deviceJSON(w, 200, mixedCredentialView(info, c, ""))
		} else {
			deviceJSON(w, 200, oscoreView(c))
		}
		return true
	case http.MethodDelete:
		if !exists {
			return false
		}
		if _, _, err := o.Server.RevokeSecurity(ep); err != nil {
			WriteProblem(w, 500, "internal_error", "Cannot revoke credential")
			return true
		}
		if !contexts.Delete(tenant, ep) {
			WriteProblem(w, 500, "internal_error", "Cannot revoke credential")
			return true
		}
		o.invalidateOSCORE(tenant, ep)
		o.Server.RemoveRegistration(ep) // it can have registered since RevokeSecurity
		data, _ := json.Marshal(struct {
			Endpoint string `json:"endpoint"`
		}{ep})
		if _, err := o.Events.Append(tenant, "lwm2m.credentials.revoked", ep, data); err != nil {
			slog.Error("Cannot append credential event", "error", err)
		}
		w.WriteHeader(http.StatusNoContent)
		return true
	case http.MethodPut:
		var input credentialInput
		if !DecodeJSON(w, r, &input) {
			return true
		}
		encoded, _ := json.Marshal(input)
		r.Body = io.NopCloser(bytes.NewReader(encoded))
		if len(input.OSCORE) == 0 {
			if exists {
				WriteProblem(w, 501, "security_mode_unsupported", "Replacing OSCORE with PSK is not supported")
				return true
			}
			return false
		}
		p, err := decodeOSCORECredential(input.OSCORE)
		if err != nil {
			WriteProblem(w, 400, "invalid_credential", "Invalid OSCORE parameters")
			return true
		}
		_, hasPSK, err := server.CheckedSecurity(o.Server.Security()).ByEndpointChecked(ep)
		if err != nil {
			WriteProblem(w, 500, "internal_error", "Cannot get credential")
			return true
		}
		if input.PSK != nil && len(input.RPK) == 0 && len(input.X509) == 0 {
			writer, ok := o.Devices.(interface {
				PutCredentialSet(string, string, server.SecurityInfo, oscore.Params) (bool, error)
			})
			owner, shared := o.Devices.(interface {
				OwnsSecurity(server.SecurityStore) bool
				OwnsOSCORECredentials(store.OSCORECredentials) bool
			})
			if !ok || !shared || !owner.OwnsSecurity(o.Server.Security()) || !owner.OwnsOSCORECredentials(contexts) {
				WriteProblem(w, 501, "security_mode_unsupported", "Atomic mixed credentials are not supported")
				return true
			}
			input.OSCORE = nil
			encodedInput, _ := json.Marshal(input)
			r.Body = io.NopCloser(bytes.NewReader(encodedInput))
			identity, encodedKey, key, generated, valid := decodePSKCredential(w, r)
			if !valid {
				return true
			}
			existed, err := writer.PutCredentialSet(tenant, ep, server.SecurityInfo{Endpoint: ep, PSKIdentity: identity, PSKKey: key}, p)
			switch {
			case errors.Is(err, server.ErrDuplicatePSKIdentity):
				WriteProblem(w, 409, "duplicate_psk_identity", "PSK identity already exists")
			case errors.Is(err, store.ErrDuplicateOSCORERecipient):
				WriteProblem(w, 409, "duplicate_oscore_recipient", "OSCORE recipient already exists")
			case errors.Is(err, store.ErrDuplicateOSCORESender):
				WriteProblem(w, 409, "duplicate_oscore_sender", "OSCORE sender tuple already exists")
			case errors.Is(err, store.ErrDeviceNotFound):
				WriteProblem(w, 404, "not_found", "Device not found")
			case err != nil:
				WriteProblem(w, 500, "internal_error", "Cannot store credential")
			default:
				o.invalidateOSCORE(tenant, ep)
				o.Server.RemoveRegistration(ep)
				info, _ := o.Server.Security().ByEndpoint(ep)
				c, _ := contexts.Get(tenant, ep)
				if !generated {
					encodedKey = ""
				} else {
					w.Header().Set("Cache-Control", "no-store")
				}
				status := http.StatusCreated
				if existed {
					status = http.StatusOK
				}
				deviceJSON(w, status, mixedCredentialView(info, c, encodedKey))
			}
			return true
		}
		if input.PSK != nil || len(input.RPK) != 0 || len(input.X509) != 0 || hasPSK {
			WriteProblem(w, 501, "security_mode_unsupported", "Mixed credentials are not supported")
			return true
		}
		_, err = contexts.Put(tenant, ep, p)
		if errors.Is(err, store.ErrDuplicateOSCORERecipient) {
			WriteProblem(w, 409, "duplicate_oscore_recipient", "OSCORE recipient already exists")
			return true
		}
		if errors.Is(err, store.ErrDuplicateOSCORESender) {
			WriteProblem(w, 409, "duplicate_oscore_sender", "OSCORE sender tuple already exists")
			return true
		}
		if errors.Is(err, store.ErrEqualOSCOREIDs) {
			WriteProblem(w, 400, "invalid_credential", "Invalid OSCORE parameters")
			return true
		}
		if err != nil {
			WriteProblem(w, 500, "internal_error", "Cannot store credential")
			return true
		}
		o.invalidateOSCORE(tenant, ep)
		o.Server.RemoveRegistration(ep)
		c, _ = contexts.Get(tenant, ep)
		status := http.StatusCreated
		if exists {
			status = http.StatusOK
		}
		deviceJSON(w, status, oscoreView(c))
		return true
	}
	return false
}

func mixedCredentialView(info server.SecurityInfo, c store.OSCORECredential, key string) any {
	return struct {
		PSK struct {
			Identity string `json:"identity"`
			Key      string `json:"key,omitempty"`
		} `json:"psk"`
		OSCORE struct {
			SenderID    string `json:"senderId"`
			RecipientID string `json:"recipientId"`
		} `json:"oscore"`
		UpdatedAt interface{} `json:"updatedAt"`
	}{PSK: struct {
		Identity string `json:"identity"`
		Key      string `json:"key,omitempty"`
	}{info.PSKIdentity, key}, OSCORE: struct {
		SenderID    string `json:"senderId"`
		RecipientID string `json:"recipientId"`
	}{"hex:" + hex.EncodeToString(c.Params.SenderID), "hex:" + hex.EncodeToString(c.Params.RecipientID)}, UpdatedAt: c.UpdatedAt}
}

func oscoreView(c store.OSCORECredential) any {
	return struct {
		OSCORE struct {
			SenderID    string `json:"senderId"`
			RecipientID string `json:"recipientId"`
		} `json:"oscore"`
		UpdatedAt interface{} `json:"updatedAt"`
	}{OSCORE: struct {
		SenderID    string `json:"senderId"`
		RecipientID string `json:"recipientId"`
	}{"hex:" + hex.EncodeToString(c.Params.SenderID), "hex:" + hex.EncodeToString(c.Params.RecipientID)}, UpdatedAt: c.UpdatedAt}
}
