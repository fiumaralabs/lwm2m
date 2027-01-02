package sqlite

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store"
)

type TrustAnchors struct {
	devices *Devices
	limit   int
}

func (d *Devices) TrustAnchors(limit int) *TrustAnchors {
	if limit <= 0 {
		limit = 1000
	}
	return &TrustAnchors{d, limit}
}

var _ apiv1.TrustAnchorStore = (*TrustAnchors)(nil)

func encodeAnchor(v any) ([]byte, error) {
	var b bytes.Buffer
	err := gob.NewEncoder(&b).Encode(v)
	return b.Bytes(), err
}
func decodeAnchor(b []byte, v any) error { return gob.NewDecoder(bytes.NewReader(b)).Decode(v) }

func (s *TrustAnchors) create(tx *sql.Tx, tenant string, a apiv1.TrustAnchor) error {
	// Take the write lock before checking uniqueness or the global limit.
	if _, err := tx.Exec(`UPDATE trust_anchors SET id=id WHERE 0`); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM trust_anchors WHERE tenant=? AND id=?`, tenant, a.ID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return apiv1.ErrTrustAnchorDuplicate
	}
	for _, c := range a.Certificates {
		if err := tx.QueryRow(`SELECT count(*) FROM trust_anchor_fingerprints WHERE tenant=? AND fingerprint=?`, tenant, c.Fingerprint).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return apiv1.ErrTrustAnchorDuplicate
		}
	}
	if err := tx.QueryRow(`SELECT count(*) FROM trust_anchors`).Scan(&n); err != nil {
		return err
	}
	if n >= s.limit {
		return apiv1.ErrTrustAnchorLimit
	}
	payload, err := encodeAnchor(a)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO trust_anchors VALUES(?,?,?)`, tenant, a.ID, payload); err != nil {
		return err
	}
	for _, c := range a.Certificates {
		if _, err = tx.Exec(`INSERT OR IGNORE INTO trust_anchor_fingerprints VALUES(?,?,?)`, tenant, c.Fingerprint, a.ID); err != nil {
			return err
		}
	}
	return nil
}
func (s *TrustAnchors) Create(tenant string, a apiv1.TrustAnchor) error {
	tx, err := s.devices.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.create(tx, tenant, a); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *TrustAnchors) List(tenant string) []apiv1.TrustAnchor {
	out, _ := s.ListChecked(tenant)
	return out
}

// ListChecked is List with store failures reported.
func (s *TrustAnchors) ListChecked(tenant string) ([]apiv1.TrustAnchor, error) {
	out := make([]apiv1.TrustAnchor, 0)
	rows, err := s.devices.db.Query(`SELECT payload FROM trust_anchors WHERE tenant=? ORDER BY id`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b []byte
		var a apiv1.TrustAnchor
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		if err := decodeAnchor(b, &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
func (s *TrustAnchors) Get(tenant, id string) (apiv1.TrustAnchor, bool) {
	a, ok, _ := s.GetChecked(tenant, id)
	return a, ok
}

// GetChecked is Get with store failures reported.
func (s *TrustAnchors) GetChecked(tenant, id string) (apiv1.TrustAnchor, bool, error) {
	var a apiv1.TrustAnchor
	ok, err := scanAnchor(s.devices.db.QueryRow(`SELECT payload FROM trust_anchors WHERE tenant=? AND id=?`, tenant, id), &a)
	return a, ok, err
}

// scanAnchor decodes the payload in row into v. No row is not an error.
func scanAnchor(row interface{ Scan(...any) error }, v any) (bool, error) {
	var b []byte
	err := row.Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil {
		err = decodeAnchor(b, v)
	}
	return err == nil, err
}
func (s *TrustAnchors) Delete(tenant, id string) bool {
	found, matched := s.DeleteMatch(tenant, id, store.WebhookMatch{})
	return found && matched
}
func (s *TrustAnchors) DeleteMatch(tenant, id string, match store.WebhookMatch) (bool, bool) {
	found, matched, err := s.DeleteMatchChecked(tenant, id, match)
	return found, matched && err == nil
}

// DeleteMatchChecked is DeleteMatch with store failures reported.
func (s *TrustAnchors) DeleteMatchChecked(tenant, id string, match store.WebhookMatch) (bool, bool, error) {
	tx, err := s.devices.db.Begin()
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`UPDATE trust_anchors SET id=id WHERE 0`); err != nil {
		return false, false, err
	}
	var a apiv1.TrustAnchor
	if ok, err := scanAnchor(tx.QueryRow(`SELECT payload FROM trust_anchors WHERE tenant=? AND id=?`, tenant, id), &a); err != nil || !ok {
		return false, false, err
	}
	payload, _ := json.Marshal(a)
	sum := sha256.Sum256(payload)
	tag := fmt.Sprintf("\"anchor-v1-%x\"", sum)
	matched := !match.Required || match.Any
	for _, v := range match.Tags {
		if v == tag {
			matched = true
		}
	}
	if !matched {
		return true, false, nil
	}
	if _, err = tx.Exec(`DELETE FROM trust_anchor_fingerprints WHERE tenant=? AND anchor_id=?`, tenant, id); err != nil {
		return true, false, err
	}
	if _, err = tx.Exec(`DELETE FROM trust_anchors WHERE tenant=? AND id=?`, tenant, id); err != nil {
		return true, false, err
	}
	return true, true, tx.Commit()
}
func (s *TrustAnchors) Replay(tenant, key string) (apiv1.TrustAnchorResult, bool) {
	r, ok, _ := s.ReplayChecked(tenant, key)
	return r, ok
}

// ReplayChecked is Replay with store failures reported.
func (s *TrustAnchors) ReplayChecked(tenant, key string) (apiv1.TrustAnchorResult, bool, error) {
	var r apiv1.TrustAnchorResult
	if key == "" {
		return r, false, nil
	}
	ok, err := scanAnchor(s.devices.db.QueryRow(`SELECT payload FROM trust_anchor_replays WHERE tenant=? AND key=? AND expires>?`, tenant, key, time.Now().UnixNano()), &r)
	return r, ok, err
}
func (s *TrustAnchors) CreateResult(tenant, key string, r apiv1.TrustAnchorResult) apiv1.TrustAnchorResult {
	capacity := func(detail string) apiv1.TrustAnchorResult {
		return apiv1.TrustAnchorResult{Problem: &apiv1.Problem{Status: 503, Code: "capacity_exceeded", Detail: detail}}
	}
	tx, err := s.devices.db.Begin()
	if err != nil {
		return capacity("Trust anchor capacity reached")
	}
	defer tx.Rollback()
	now := time.Now()
	if key != "" {
		if _, err = tx.Exec(`DELETE FROM trust_anchor_replays WHERE expires<=?`, now.UnixNano()); err != nil {
			return capacity("Replay capacity reached")
		}
		var b []byte
		err = tx.QueryRow(`SELECT payload FROM trust_anchor_replays WHERE tenant=? AND key=?`, tenant, key).Scan(&b)
		if err == nil {
			var existing apiv1.TrustAnchorResult
			if decodeAnchor(b, &existing) == nil {
				return existing
			}
			return capacity("Replay capacity reached")
		}
		if err != sql.ErrNoRows {
			return capacity("Replay capacity reached")
		}
		var n int
		if tx.QueryRow(`SELECT count(*) FROM trust_anchor_replays`).Scan(&n) != nil || n >= 10000 {
			return capacity("Replay capacity reached")
		}
	}
	if r.Problem == nil && r.Anchor != nil {
		a := *r.Anchor
		a.Manual, a.ESTIssuer = true, false
		r.Anchor = &a
		if err = s.create(tx, tenant, *r.Anchor); err != nil {
			r.Anchor = nil
			if errors.Is(err, apiv1.ErrTrustAnchorDuplicate) {
				r.Problem = &apiv1.Problem{Status: 409, Code: "duplicate_trust_anchor", Detail: "Certificate already exists"}
			} else {
				return capacity("Trust anchor capacity reached")
			}
		}
	}
	if key != "" {
		snapshot := r
		if r.Anchor != nil {
			a := *r.Anchor
			a.PEM = ""
			snapshot.Anchor = &a
		}
		b, e := encodeAnchor(snapshot)
		if e != nil {
			return capacity("Replay capacity reached")
		}
		if _, e = tx.Exec(`INSERT INTO trust_anchor_replays VALUES(?,?,?,?)`, tenant, key, b, now.Add(24*time.Hour).UnixNano()); e != nil {
			return capacity("Replay capacity reached")
		}
	}
	if tx.Commit() != nil {
		return capacity("Trust anchor capacity reached")
	}
	if r.Anchor != nil {
		a := *r.Anchor
		a.Certificates = append([]apiv1.TrustAnchorCertificate(nil), a.Certificates...)
		r.Anchor = &a
	}
	if r.Problem != nil {
		p := *r.Problem
		r.Problem = &p
	}
	return r
}
