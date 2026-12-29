package postgres

import "github.com/fiumaralabs/lwm2m/apiv1"

var _ apiv1.ESTIssuerRotator = (*TrustAnchors)(nil)

// PutConfigRotatingIssuerAnchor replaces the issuer and its configuration atomically.
func (s *TrustAnchors) PutConfigRotatingIssuerAnchor(tenant string, c apiv1.ESTConfig, a apiv1.TrustAnchor) (bool, error) {
	if err := apiv1.ValidateESTIssuerAnchor(c, a); err != nil {
		return false, err
	}
	tx, err := s.devices.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err = lockAnchors(tx); err != nil {
		return false, err
	}
	rows, err := tx.Query(`SELECT id,payload FROM trust_anchors WHERE tenant=$1`, tenant)
	if err != nil {
		return false, err
	}
	var ids []string
	ambiguous := false
	for rows.Next() {
		var id string
		var b []byte
		var old apiv1.TrustAnchor
		if err = rows.Scan(&id, &b); err == nil {
			err = decodeAnchor(b, &old)
		}
		if err != nil {
			rows.Close()
			return false, err
		}
		if old.ESTIssuer {
			ids = append(ids, id)
		} else if !old.Manual {
			ambiguous = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	if ambiguous {
		return false, apiv1.ErrESTIssuerOwnershipAmbiguous
	}
	for _, id := range ids {
		if _, err = tx.Exec(`DELETE FROM trust_anchor_fingerprints WHERE tenant=$1 AND anchor_id=$2`, tenant, id); err != nil {
			return false, err
		}
		if _, err = tx.Exec(`DELETE FROM trust_anchors WHERE tenant=$1 AND id=$2`, tenant, id); err != nil {
			return false, err
		}
	}
	a.ESTIssuer, a.Manual = true, false
	if err = s.create(tx, tenant, a); err != nil {
		return false, err
	}
	res, err := tx.Exec(`INSERT INTO est_configs (tenant,enabled,certificate,private_key,validity_days,selector) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (tenant) DO NOTHING`, tenant, c.Enabled, c.Certificate, c.PrivateKey, c.ValidityDays, c.Selector)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		if _, err = tx.Exec(`UPDATE est_configs SET enabled=$2,certificate=$3,private_key=$4,validity_days=$5,selector=$6 WHERE tenant=$1`, tenant, c.Enabled, c.Certificate, c.PrivateKey, c.ValidityDays, c.Selector); err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return n == 0, nil
}
