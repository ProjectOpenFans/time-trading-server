package files

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

const uploadLifetime = 10 * time.Minute

type Store interface {
	SignPut(context.Context, string, Input) (string, error)
	Inspect(context.Context, string) (int64, string, []byte, error)
	Open(context.Context, string) (io.ReadCloser, error)
	Download(context.Context, string, string) (string, error)
	Delete(context.Context, string) error
}

type Service struct {
	db     *sql.DB
	store  Store
	prefix string
	now    func() time.Time
}

func New(db *sql.DB, store Store, console bool) *Service {
	prefix := "files/"
	if console {
		prefix = "console/"
	}
	return &Service{db: db, store: store, prefix: prefix, now: time.Now}
}

type Upload struct {
	FileID    string            `json:"file_id"`
	UploadURL string            `json:"upload_url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expires_at"`
}

func (s *Service) Create(ctx context.Context, a Scope, in Input) (Upload, error) {
	in.Name = strings.TrimSpace(in.Name)
	if !in.valid() || (a.DraftID != 0 && in.Purpose != Trade) {
		return Upload{}, ErrInvalid
	}
	if s.store == nil {
		return Upload{}, ErrUnavailable
	}
	id := rand.Text()
	key := s.prefix + id
	at := s.now().UTC()
	u, err := s.store.SignPut(ctx, key, in)
	if err != nil {
		return Upload{}, storageError(err)
	}
	if err := s.reserve(ctx, a, in, id, key, at); err != nil {
		return Upload{}, err
	}
	return Upload{FileID: id, UploadURL: u, Headers: map[string]string{"Content-Type": in.ContentType, "x-cos-forbid-overwrite": "true"}, ExpiresAt: at.Add(uploadLifetime)}, nil
}

func (s *Service) reserve(ctx context.Context, a Scope, in Input, id, key string, at time.Time) error {
	if a.DraftID == 0 {
		if a.UserID <= 0 {
			return ErrNotFound
		}
		_, err := s.db.ExecContext(ctx, `INSERT INTO media_files(id,object_key,owner_id,purpose,name,content_type,size_bytes,state,created_at)
			VALUES(?,?,?,?,?,?,?,'pending',?)`, id, key, a.UserID, in.Purpose, in.Name, in.ContentType, in.SizeBytes, at.Unix())
		return err
	}
	const openDraft = ` FROM buy_requests r WHERE r.id=? AND ` + draftOwner + ` AND NOT EXISTS(SELECT 1 FROM buy_request_publications p WHERE p.buy_request_id=r.id)`
	var created string
	err := s.db.QueryRowContext(ctx, `INSERT INTO media_files(id,object_key,owner_id,draft_id,purpose,name,content_type,size_bytes,state,created_at)
		SELECT ?,?,r.buyer_id,CASE WHEN r.buyer_id IS NULL THEN r.id END,?,?,?,?,'pending',?`+openDraft+`
		AND (r.buyer_id IS NOT NULL OR (SELECT count(*) FROM media_files f WHERE f.draft_id=r.id AND f.created_at>?)<9) RETURNING id`,
		id, key, in.Purpose, in.Name, in.ContentType, in.SizeBytes, at.Unix(), a.DraftID, a.UserID, a.hashes(), at.Add(-uploadLifetime).Unix()).Scan(&created)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var open bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+openDraft+")", a.DraftID, a.UserID, a.hashes()).Scan(&open); err != nil {
		return err
	}
	if open {
		return ErrQuota
	}
	return ErrNotFound
}

func storageError(err error) error {
	if errors.Is(err, ErrPending) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

type record struct {
	File
	key     string
	state   string
	created int64
}

const fileColumns = `SELECT f.id,f.name,f.size_bytes,f.content_type,f.purpose,f.object_key,f.state,f.created_at FROM media_files f`
const owned = `(f.owner_id=? OR EXISTS(SELECT 1 FROM buy_requests r WHERE r.id=f.draft_id AND r.id=? AND ` + draftOwner + `))`

func readRecord(row *sql.Row) (record, error) {
	var r record
	var purpose string
	err := row.Scan(&r.FileID, &r.Name, &r.SizeBytes, &r.ContentType, &purpose, &r.key, &r.state, &r.created)
	if errors.Is(err, sql.ErrNoRows) {
		return record{}, ErrNotFound
	}
	r.URL = fileURL(r.FileID, purpose)
	return r, err
}

func (s *Service) Complete(ctx context.Context, a Scope, id string) (File, error) {
	query := fileColumns + " WHERE f.id=? AND f.state!='deleting' AND " + owned
	args := []any{id, a.UserID, a.DraftID, a.UserID, a.hashes()}
	r, err := readRecord(s.db.QueryRowContext(ctx, query, args...))
	if err != nil {
		return File{}, err
	}
	if r.state == "ready" {
		return r.File, nil
	}
	if s.store == nil {
		return File{}, ErrUnavailable
	}
	if !s.now().Before(time.Unix(r.created, 0).Add(uploadLifetime)) {
		return File{}, ErrExpired
	}
	size, declared, head, err := s.store.Inspect(ctx, r.key)
	if err != nil {
		return File{}, storageError(err)
	}
	ct, _, err := mime.ParseMediaType(declared)
	if err != nil || ct != r.ContentType || size != r.SizeBytes || http.DetectContentType(head) != r.ContentType {
		return File{}, ErrInvalid
	}
	var done string
	err = s.db.QueryRowContext(ctx, "UPDATE media_files AS f SET state='ready' WHERE f.id=? AND state IN ('ready','pending') AND "+owned+" RETURNING id", args...).Scan(&done)
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, ErrNotFound
	}
	return r.File, err
}

const publicReference = `EXISTS(SELECT 1 FROM profiles p WHERE p.avatar_file_id=f.id)
	OR EXISTS(SELECT 1 FROM seller_listings l,json_each(l.attachments) a WHERE a.value->>'$.file_id'=f.id)`
const requestReference = `SELECT 1 FROM buy_requests r,json_each(r.attachments) a WHERE a.value->>'$.file_id'=f.id`
const versionReference = `SELECT 1 FROM booking_contract_versions v JOIN bookings b ON b.id=v.booking_id
	JOIN buy_requests r ON r.id=b.buy_request_id,json_each(v.attachments) a WHERE a.value->>'$.file_id'=f.id`

type Content struct {
	File
	Body     io.ReadCloser
	Location string
}

func (s *Service) Read(ctx context.Context, a Scope, id string, download bool) (Content, error) {
	r, err := readRecord(s.db.QueryRowContext(ctx, fileColumns+` WHERE f.id=? AND f.state='ready' AND
		(f.owner_id=? OR EXISTS(SELECT 1 FROM buy_requests r WHERE r.id=f.draft_id AND `+draftOwner+`)
		OR `+publicReference+` OR EXISTS(`+requestReference+` AND `+draftOwner+`)
		OR EXISTS(`+versionReference+` AND (r.buyer_id=? OR b.seller_id=?)))`, id, a.UserID, a.UserID, a.hashes(), a.UserID, a.hashes(), a.UserID, a.UserID))
	if err != nil {
		return Content{}, err
	}
	if s.store == nil {
		return Content{}, ErrUnavailable
	}
	out := Content{File: r.File}
	if download || r.ContentType == "application/pdf" {
		out.Location, err = s.store.Download(ctx, r.key, r.Name)
	} else {
		out.Body, err = s.store.Open(ctx, r.key)
	}
	if err != nil {
		return Content{}, storageError(err)
	}
	return out, nil
}

func (s *Service) Prune(ctx context.Context) error {
	if s.store == nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `UPDATE media_files AS f SET state='deleting' WHERE id IN (
		SELECT f.id FROM media_files f WHERE f.state='deleting' OR (f.created_at<? AND NOT (
		`+publicReference+` OR EXISTS(`+requestReference+`) OR EXISTS(`+versionReference+`)
		OR EXISTS(SELECT 1 FROM conversation_messages m,json_tree(m.draft_context) j WHERE j.atom=f.id)
		OR EXISTS(SELECT 1 FROM conversation_messages m,json_tree(m.cards) j WHERE j.atom=f.id)
		OR EXISTS(SELECT 1 FROM conversation_messages m,json_tree(m.state_update) j WHERE j.atom=f.id)))
		ORDER BY f.created_at LIMIT 100) RETURNING id,object_key`, s.now().Add(-24*time.Hour).Unix())
	if err != nil {
		return err
	}
	type item struct{ id, key string }
	var batch []item
	for rows.Next() {
		var f item
		if err := rows.Scan(&f.id, &f.key); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, f)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var failed error
	for _, f := range batch {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.store.Delete(ctx, f.key); err != nil {
			failed = errors.Join(failed, storageError(err))
			continue
		}
		if _, err := s.db.ExecContext(ctx, "DELETE FROM media_files WHERE id=? AND state='deleting'", f.id); err != nil {
			return err
		}
	}
	return failed
}
