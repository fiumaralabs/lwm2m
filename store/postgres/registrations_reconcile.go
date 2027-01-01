package postgres

import "encoding/json"

// scheduleReconcile coalesces transactions without keeping a goroutine per add.
func (s *Registrations) scheduleReconcile() {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	s.dirty = true
	if s.reconciling {
		return
	}
	s.reconciling = true
	go func() {
		for {
			s.reconcileMu.Lock()
			if !s.dirty {
				s.reconciling = false
				s.reconcileMu.Unlock()
				return
			}
			s.dirty = false
			s.reconcileMu.Unlock()
			s.reconcileLive()
		}
	}()
}

func (s *Registrations) reconcileLive() {
	// PostgreSQL reads do not wait for an uncommitted replacement. The table
	// lock is a barrier against AddTx's conflicting lock. Release it before
	// taking mu to avoid a lock inversion with Add.
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	_, err = tx.Exec("LOCK TABLE registrations IN SHARE MODE")
	_ = tx.Rollback()
	if err != nil {
		return
	}

	if s.lock() != nil {
		return
	}
	defer s.unlock()
	rows, err := s.db.Query("SELECT payload FROM registrations")
	if err != nil {
		return
	}
	defer rows.Close()
	tokens := make(map[string]string)
	for rows.Next() {
		var payload []byte
		var record registrationRecord
		if rows.Scan(&payload) != nil || json.Unmarshal(payload, &record) != nil {
			return
		}
		tokens[record.Registration.ID] = record.Token
	}
	if rows.Err() != nil {
		return
	}
	for id, live := range s.live {
		if token, ok := tokens[id]; !ok || live.token != token {
			delete(s.live, id)
		}
	}
}
