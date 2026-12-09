package discovery

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

func TestQueuedValuationsUseCityAtEachRevision(t *testing.T) {
	db := scoringDB(t, filepath.Join(t.TempDir(), "city.db"))
	id := addSellers(t, db, 1)[0]
	scoreTx(t, db, func(tx *sql.Tx) error {
		if err := QueueValuation(t.Context(), tx, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(t.Context(), "UPDATE profiles SET city='杭州' WHERE user_id=?", id); err != nil {
			return err
		}
		return QueueValuation(t.Context(), tx, id)
	})
	scorer := &sampleScorer{value: 44000}
	drainScores(t, NewWorker(db, scorer))
	if !slices.Equal(scorer.quoteCities, []string{"上海", "杭州"}) {
		t.Fatal(scorer.quoteCities)
	}
}
