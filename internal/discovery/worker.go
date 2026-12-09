package discovery

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"
)

type Person struct {
	Bio      string   `json:"bio"`
	City     string   `json:"city"`
	ID       string   `json:"id"`
	Nickname string   `json:"nickname"`
	Tags     []string `json:"tags"`
}

var Lanes = [...]string{"金融", "科技", "学术", "艺术", "体育", "其他"}

type CardScore struct {
	Look, Clear int64
	Lane        string
}

type Scorer interface {
	ScoreCards(context.Context, []Person) (map[string]CardScore, error)
	ScoreFits(context.Context, Person, []Person) (map[string]int64, error)
	ValueTags(context.Context, []string, string) (Valuation, error)
}

type Worker struct {
	db    *sql.DB
	model Scorer
}

func NewWorker(db *sql.DB, model Scorer) *Worker { return &Worker{db: db, model: model} }

type job struct {
	id, seller, revision, viewer, viewerRevision int64
	kind, tags, city                             string
}

func (w *Worker) claim(ctx context.Context, token string, now time.Time) ([]job, error) {
	rows, err := w.db.QueryContext(ctx, `WITH first AS MATERIALIZED (
		SELECT kind,viewer_id,viewer_revision FROM discovery_jobs
		WHERE failed=0 AND ready_at<=? ORDER BY id LIMIT 1
	), batch AS MATERIALIZED (
		SELECT j.id FROM discovery_jobs j JOIN first f ON j.kind=f.kind AND j.viewer_id IS f.viewer_id AND j.viewer_revision=f.viewer_revision
		WHERE j.failed=0 AND j.ready_at<=? ORDER BY j.id
		LIMIT coalesce((SELECT CASE kind WHEN 'card' THEN 8 WHEN 'fit' THEN 10 ELSE 1 END FROM first),0)
	)
	UPDATE discovery_jobs SET claim=?, ready_at=? WHERE id IN (SELECT id FROM batch)
	RETURNING id,kind,seller_id,seller_revision,ifnull(viewer_id,0),viewer_revision,ifnull(valuation_tags,''),ifnull(valuation_city,'')`,
		now.Unix(), now.Unix(), token, now.Add(5*time.Minute).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.kind, &j.seller, &j.revision, &j.viewer, &j.viewerRevision, &j.tags, &j.city); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

type versionedPerson struct {
	Person
	revision int64
}

func (w *Worker) people(ctx context.Context, jobs []job) (Person, []Person, error) {
	first := jobs[0]
	ids := []int64{first.viewer}
	for _, j := range jobs {
		ids = append(ids, j.seller)
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return Person{}, nil, err
	}
	rows, err := w.db.QueryContext(ctx, `SELECT p.user_id,p.nickname,p.city,l.bio,l.card_revision,
		(SELECT json_group_array(tag ORDER BY position) FROM listing_tags WHERE user_id=p.user_id)
		FROM seller_listings l JOIN profiles p ON l.user_id=p.user_id WHERE p.user_id IN (SELECT value FROM json_each(?))`, string(raw))
	if err != nil {
		return Person{}, nil, err
	}
	defer rows.Close()
	byID := make(map[int64]versionedPerson, len(ids))
	for rows.Next() {
		var p versionedPerson
		var id int64
		var tags []byte
		if err := rows.Scan(&id, &p.Nickname, &p.City, &p.Bio, &p.revision, &tags); err != nil {
			return Person{}, nil, err
		}
		if err := json.Unmarshal(tags, &p.Tags); err != nil {
			return Person{}, nil, err
		}
		p.ID = strconv.FormatInt(id, 10)
		byID[id] = p
	}
	if err := rows.Err(); err != nil {
		return Person{}, nil, err
	}
	viewer := byID[first.viewer]
	if first.kind == "fit" && viewer.revision != first.viewerRevision {
		return Person{}, nil, nil
	}
	var people []Person
	for _, j := range jobs {
		p := byID[j.seller]
		if p.revision == j.revision {
			people = append(people, p.Person)
		}
	}
	return viewer.Person, people, nil
}

type batchResult struct {
	cards     map[string]CardScore
	fits      map[string]int64
	valuation *Valuation
}

func (r batchResult) save(ctx context.Context, tx *sql.Tx, j job) error {
	id := strconv.FormatInt(j.seller, 10)
	if c, ok := r.cards[id]; ok {
		_, err := tx.ExecContext(ctx, `UPDATE seller_listings SET look_score=?, clear_score=?, lane=? WHERE user_id=? AND card_revision=?`,
			c.Look, c.Clear, c.Lane, j.seller, j.revision)
		return err
	}
	if fit, ok := r.fits[id]; ok {
		_, err := tx.ExecContext(ctx, `UPDATE discovery_fits SET fit=?,seller_revision=?,viewer_revision=?
			WHERE viewer_id=? AND seller_id=?
			AND (SELECT card_revision FROM seller_listings WHERE user_id=viewer_id)=?
			AND (SELECT card_revision FROM seller_listings WHERE user_id=seller_id)=?`,
			fit, j.revision, j.viewerRevision, j.viewer, j.seller, j.viewerRevision, j.revision)
		return err
	}
	if q := r.valuation; q != nil {
		suggestions, err := json.Marshal(append([]string{}, q.TagSuggestions...))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE seller_listings SET suggested_hourly_rate_cents=?, valuation_explanation=?, valuation_tag_suggestions=?
			WHERE user_id=? AND valuation_revision=?`, q.SuggestedHourlyRateCents, q.Explanation, string(suggestions), j.seller, j.revision)
		return err
	}
	return nil
}

func (w *Worker) complete(ctx context.Context, token string, jobs []job, r batchResult) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, j := range jobs {
		res, err := tx.ExecContext(ctx, `DELETE FROM discovery_jobs WHERE id=? AND claim=?`, j.id, token)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			if err := r.save(ctx, tx, j); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (w *Worker) process(ctx context.Context) (bool, error) {
	token := rand.Text()
	jobs, err := w.claim(ctx, token, time.Now())
	if err != nil || len(jobs) == 0 {
		return false, err
	}
	defer func() {
		if ctx.Err() != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = w.db.ExecContext(cleanup, `UPDATE discovery_jobs SET ready_at=0, claim=NULL WHERE claim=?`, token)
		}
	}()
	first := jobs[0]
	call, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	var r batchResult
	if first.kind == "valuation" {
		var tags []string
		if err := json.Unmarshal([]byte(first.tags), &tags); err != nil {
			return false, err
		}
		var q Valuation
		q, err = w.model.ValueTags(call, tags, first.city)
		r.valuation = &q
	} else {
		viewer, people, readErr := w.people(ctx, jobs)
		if readErr != nil {
			return false, readErr
		}
		if len(people) > 0 {
			if first.kind == "card" {
				r.cards, err = w.model.ScoreCards(call, people)
			} else {
				r.fits, err = w.model.ScoreFits(call, viewer, people)
			}
		}
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		_, markErr := w.db.ExecContext(ctx, `UPDATE discovery_jobs SET failed=1,claim=NULL WHERE claim=?`, token)
		return true, errors.Join(fmt.Errorf("score %s batch from job %d: %w", first.kind, first.id, err), markErr)
	}
	return true, w.complete(ctx, token, jobs, r)
}

func (w *Worker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		worked, err := w.process(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("discovery worker: %v", err)
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
