package leshanapi

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/fiumaralabs/lwm2m/security/oscore"
)

type oscoreJSON struct {
	Recipient *string `json:"rid"`
	Sender    *string `json:"sid"`
	Secret    *string `json:"msec"`
	Salt      *string `json:"msalt,omitempty"`
	AEAD      *int    `json:"aead,omitempty"`
	HKDF      *int    `json:"hkdf,omitempty"`
}

func decodeLeshanOSCORE(raw json.RawMessage) (oscore.Params, error) {
	var j oscoreJSON
	var p oscore.Params
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if string(raw) == "null" || decoder.Decode(&j) != nil || j.Recipient == nil || j.Sender == nil || j.Secret == nil {
		return p, errors.New("missing OSCORE fields")
	}
	var err error
	if p.RecipientID, err = hex.DecodeString(*j.Recipient); err != nil {
		return p, err
	}
	if p.SenderID, err = hex.DecodeString(*j.Sender); err != nil {
		return p, err
	}
	if p.MasterSecret, err = hex.DecodeString(*j.Secret); err != nil {
		return p, err
	}
	if j.Salt != nil {
		if p.MasterSalt, err = hex.DecodeString(*j.Salt); err != nil {
			return p, err
		}
	}
	p.AEAD = 10
	p.HKDF = -10
	if j.AEAD != nil {
		p.AEAD = *j.AEAD
	}
	if j.HKDF != nil {
		p.HKDF = *j.HKDF
	}
	if bytes.Equal(p.SenderID, p.RecipientID) {
		return p, errors.New("equal OSCORE IDs")
	}
	_, err = oscore.New(p)
	return p, err
}

func encodeOSCORE(p oscore.Params) json.RawMessage {
	rid, sid, secret := hex.EncodeToString(p.RecipientID), hex.EncodeToString(p.SenderID), hex.EncodeToString(p.MasterSecret)
	aead, hkdf := p.AEAD, p.HKDF
	if aead == 0 {
		aead = 10
	}
	if hkdf == 0 {
		hkdf = -10
	}
	j := oscoreJSON{Recipient: &rid, Sender: &sid, Secret: &secret, AEAD: &aead, HKDF: &hkdf}
	if p.MasterSalt != nil {
		salt := hex.EncodeToString(p.MasterSalt)
		j.Salt = &salt
	}
	raw, _ := json.Marshal(j)
	return raw
}
