package apiv1

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/fiumaralabs/lwm2m/security/oscore"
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
	if string(raw) == "null" || json.Unmarshal(raw, &in) != nil {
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
	p.AEAD, p.HKDF = in.AEAD, in.HMAC
	_, err = oscore.New(p)
	return p, err
}
