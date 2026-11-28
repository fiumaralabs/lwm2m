package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestStateContract(t *testing.T) {
	t.Run("memory", func(t *testing.T) { storetest.State(t, &memory.State{}) })
	t.Run("sqlite", func(t *testing.T) {
		db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		provider, ok := any(db).(interface{ State() store.State })
		if !ok {
			t.Fatal("SQLite state store not implemented")
		}
		storetest.State(t, provider.State())
	})
}
