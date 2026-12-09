package discovery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/sqlite"
)

type sampleScorer struct {
	cardBatches, fitBatches []int
	quoteCities             []string
	quotes                  [][]string
	value                   int64
	failCards               bool
}

func (m *sampleScorer) ScoreCards(_ context.Context, people []Person) (map[string]CardScore, error) {
	m.cardBatches = append(m.cardBatches, len(people))
	scores := map[string]CardScore{}
	for _, p := range people {
		scores[p.ID] = CardScore{Look: 23, Clear: 13, Lane: "体育"}
	}
	if m.failCards {
		return scores, errors.New("invalid batch")
	}
	return scores, nil
}
func (m *sampleScorer) ScoreFits(_ context.Context, viewer Person, people []Person) (map[string]int64, error) {
	m.fitBatches = append(m.fitBatches, len(people))
	scores := map[string]int64{}
	for _, p := range people {
		if p.ID == viewer.ID || !slices.Equal(p.Tags, []string{"第一", "第二", "第三", "第四"}) {
			return nil, fmt.Errorf("unexpected fit input %+v", p)
		}
		scores[p.ID] = 22
	}
	return scores, nil
}
func (m *sampleScorer) ValueTags(_ context.Context, tags []string, city string) (Valuation, error) {
	m.quoteCities = append(m.quoteCities, city)
	m.quotes = append(m.quotes, tags)
	return Valuation{SuggestedHourlyRateCents: m.value, Explanation: "按公开标签估价"}, nil
}

func scoringDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
func scoreTx(t *testing.T, db *sql.DB, apply func(*sql.Tx) error) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := apply(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
func addSellers(t *testing.T, db *sql.DB, n int) []int64 {
	t.Helper()
	ids := make([]int64, n)
	ctx := t.Context()
	scoreTx(t, db, func(tx *sql.Tx) error {
		for i := range ids {
			id := int64(i + 1)
			ids[i] = id
			if _, err := tx.ExecContext(ctx, `INSERT INTO users(id,email,password_hash,created_at,updated_at) VALUES(?,?,'hash',0,0)`, id, fmt.Sprintf("u%d@example.test", id)); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO profiles(user_id,handle,nickname,city,gender,created_at,updated_at) VALUES(?,?,'昵称','上海','female',0,0)`, id, fmt.Sprintf("USER%d", id)); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO seller_listings(user_id,first_listed_at,updated_at,expected_hourly_rate_cents) VALUES(?,0,0,100)`, id); err != nil {
				return err
			}
			for position, tag := range []string{"第一", "第二", "第三", "第四"} {
				if _, err := tx.ExecContext(ctx, `INSERT INTO listing_tags(user_id,position,tag) VALUES(?,?,?)`, id, position, tag); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return ids
}

func drainScores(t *testing.T, w *Worker) {
	t.Helper()
	for range 100 {
		worked, err := w.process(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	t.Fatal("score queue did not drain")
}

func TestScoringBatchesSurviveRestartAndReuseDirectedFits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rank.db")
	db := scoringDB(t, path)
	ctx := t.Context()
	ids := addSellers(t, db, 12)
	scoreTx(t, db, func(tx *sql.Tx) error {
		for _, id := range ids {
			if err := QueueCard(ctx, tx, id); err != nil {
				return err
			}
		}
		if err := RequestFits(ctx, tx, 1, ids); err != nil {
			return err
		}
		return QueueValuation(ctx, tx, 2)
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = scoringDB(t, path)
	model := &sampleScorer{value: 200}
	w := NewWorker(db, model)
	drainScores(t, w)
	if !slices.Equal(model.cardBatches, []int{8, 4}) || !slices.Equal(model.fitBatches, []int{10, 1}) || len(model.quotes) != 1 || !slices.Equal(model.quotes[0], []string{"第一", "第二", "第三", "第四"}) {
		t.Fatalf("batches %+v", model)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM discovery_fits WHERE viewer_id=1 AND fit=22 AND seller_revision=1 AND viewer_revision=1`).Scan(&count); err != nil || count != 11 {
		t.Fatal(count, err)
	}
	scoreTx(t, db, func(tx *sql.Tx) error {
		if err := RequestFits(ctx, tx, 1, ids); err != nil {
			return err
		}
		return RequestFits(ctx, tx, 2, []int64{1})
	})
	drainScores(t, w)
	if !slices.Equal(model.fitBatches, []int{10, 1, 1}) {
		t.Fatal(model.fitBatches)
	}
	scoreTx(t, db, func(tx *sql.Tx) error { return CardChanged(ctx, tx, 2) })
	drainScores(t, w)
	if !slices.Equal(model.fitBatches, []int{10, 1, 1, 1, 1}) {
		t.Fatal("changed card must rescore both directions", model.fitBatches)
	}
}

func TestLateScoresCannotOverwriteNewerEdits(t *testing.T) {
	db := scoringDB(t, filepath.Join(t.TempDir(), "late.db"))
	ctx := t.Context()
	ids := addSellers(t, db, 2)
	scoreTx(t, db, func(tx *sql.Tx) error {
		if err := QueueCard(ctx, tx, 2); err != nil {
			return err
		}
		if err := RequestFits(ctx, tx, 1, ids); err != nil {
			return err
		}
		return QueueValuation(ctx, tx, 2)
	})
	model := &sampleScorer{value: 500}
	w := NewWorker(db, model)
	now := time.Now()
	var claims [][]job
	for _, key := range []string{"card", "fit", "valuation"} {
		js, err := w.claim(ctx, key, now)
		if err != nil || len(js) != 1 || js[0].kind != key {
			t.Fatal(js, err)
		}
		claims = append(claims, js)
	}
	scoreTx(t, db, func(tx *sql.Tx) error {
		if err := CardChanged(ctx, tx, 2); err != nil {
			return err
		}
		return QueueValuation(ctx, tx, 2)
	})
	drainScores(t, w)
	for i, r := range []batchResult{{cards: map[string]CardScore{"2": {Look: 2, Clear: 1, Lane: "其他"}}}, {fits: map[string]int64{"2": 1}}, {valuation: &Valuation{SuggestedHourlyRateCents: 1, Explanation: "旧结果"}}} {
		if err := w.complete(ctx, claims[i][0].kind, claims[i], r); err != nil {
			t.Fatal(err)
		}
	}
	var look, fit, guide int64
	if err := db.QueryRowContext(ctx, `SELECT look_score,fit,suggested_hourly_rate_cents FROM seller_listings JOIN discovery_fits ON seller_id=user_id WHERE user_id=2`).Scan(&look, &fit, &guide); err != nil || look != 23 || fit != 22 || guide != 500 {
		t.Fatal(look, fit, guide, err)
	}
	model.value = 0
	scoreTx(t, db, func(tx *sql.Tx) error { return QueueValuation(ctx, tx, 2) })
	drainScores(t, w)
	if err := db.QueryRowContext(ctx, `SELECT suggested_hourly_rate_cents FROM seller_listings WHERE user_id=2`).Scan(&guide); err != nil || guide != 0 {
		t.Fatal(guide, err)
	}
}

func TestFailedBatchPreservesAllStoredScores(t *testing.T) {
	db := scoringDB(t, filepath.Join(t.TempDir(), "failed.db"))
	ctx := t.Context()
	ids := addSellers(t, db, 2)
	scoreTx(t, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE seller_listings SET look_score=12`); err != nil {
			return err
		}
		for _, id := range ids {
			if err := QueueCard(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	w := NewWorker(db, &sampleScorer{failCards: true})
	if worked, err := w.process(ctx); !worked || err == nil {
		t.Fatal(worked, err)
	}
	var old, failed int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM seller_listings WHERE look_score=12),(SELECT count(*) FROM discovery_jobs WHERE failed=1)`).Scan(&old, &failed); err != nil || old != 2 || failed != 2 {
		t.Fatal(old, failed, err)
	}
}
