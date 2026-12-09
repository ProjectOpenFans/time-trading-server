package files

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	Avatar    = "avatar"
	Portfolio = "portfolio"
	Trade     = "trade"
)

var (
	ErrInvalid     = errors.New("invalid file")
	ErrNotFound    = errors.New("file not found")
	ErrPending     = errors.New("file not uploaded")
	ErrExpired     = errors.New("upload expired")
	ErrQuota       = errors.New("upload quota reached")
	ErrUnavailable = errors.New("file storage unavailable")
)

type File struct {
	FileID      string `json:"file_id"`
	Name        string `json:"name"`
	SizeBytes   int64  `json:"size_bytes"`
	ContentType string `json:"content_type"`
	URL         string `json:"url"`
}

type Input struct {
	Purpose     string `json:"purpose"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
}

func (in Input) valid() bool {
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 180 || strings.ContainsAny(in.Name, "/\\") || strings.IndexFunc(in.Name, unicode.IsControl) >= 0 || in.SizeBytes <= 0 {
		return false
	}
	image := in.ContentType == "image/png" || in.ContentType == "image/jpeg" || in.ContentType == "image/webp"
	switch in.Purpose {
	case Avatar:
		return image && in.SizeBytes <= 5<<20
	case Portfolio, Trade:
		return (image || in.ContentType == "application/pdf") && in.SizeBytes <= 20<<20
	}
	return false
}

var fileIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

func ValidIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] || !fileIDPattern.MatchString(id) {
			return false
		}
		seen[id] = true
	}
	return true
}

func IDs(items []File) []string {
	ids := make([]string, len(items))
	for i, f := range items {
		ids[i] = f.FileID
	}
	return ids
}

func fileURL(id, purpose string) string {
	if purpose == Trade {
		return "/api/buy-requests/files/" + id
	}
	return "/api/files/" + id
}

type Reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Scope struct {
	UserID      int64
	DraftID     int64
	GuestHashes string
}

func (a Scope) hashes() string {
	if a.GuestHashes == "" {
		return "[]"
	}
	return a.GuestHashes
}

const draftOwner = "(r.buyer_id=? OR r.guest_hash IN (SELECT value FROM json_each(?)))"

const contractReference = `EXISTS (SELECT 1 FROM booking_contract_versions v,json_each(v.attachments) a
	WHERE v.booking_id=? AND a.value->>'$.file_id'=f.id)`

type Binding struct {
	UserID         int64
	Purpose        string
	DraftID        int64
	TargetID       *int64
	BookingID      int64
	BeforeRetarget []File
}

func Resolve(ctx context.Context, q Reader, b Binding, ids []string) ([]File, error) {
	limit := 9
	if b.Purpose == Portfolio {
		limit = 10
	}
	if b.Purpose == Avatar {
		limit = 1
	}
	if !ValidIDs(ids, limit) {
		return nil, ErrInvalid
	}
	result := make([]File, 0, len(ids))
	for _, id := range ids {
		var f File
		err := q.QueryRowContext(ctx, `SELECT f.id,f.name,f.size_bytes,f.content_type FROM media_files f
			WHERE f.id=? AND f.state='ready' AND f.purpose=? AND (
			f.owner_id=? OR f.draft_id=? OR `+contractReference+` OR EXISTS (
                SELECT 1 FROM buy_request_reissue_receipts receipt JOIN buy_requests source ON source.id=receipt.source_request_id,json_each(source.attachments) a
                WHERE receipt.buy_request_id=? AND source.buyer_id=? AND source.target_user_id IS ? AND a.value->>'$.file_id'=f.id) OR EXISTS (
				SELECT 1 FROM buy_request_rebook_receipts receipt JOIN bookings b ON b.id=receipt.source_booking_id
				JOIN booking_contract_versions v ON v.booking_id=b.id AND v.version_no=b.final_version_no,json_each(v.attachments) a
				WHERE receipt.buy_request_id=? AND b.seller_id=? AND a.value->>'$.file_id'=f.id))`,
			id, b.Purpose, b.UserID, b.DraftID, b.BookingID, b.DraftID, b.UserID, b.TargetID, b.DraftID, b.TargetID).Scan(&f.FileID, &f.Name, &f.SizeBytes, &f.ContentType)
		if errors.Is(err, sql.ErrNoRows) {
			if slices.ContainsFunc(b.BeforeRetarget, func(f File) bool { return f.FileID == id }) {
				continue
			}
			return nil, ErrInvalid
		}
		if err != nil {
			return nil, err
		}
		f.URL = fileURL(f.FileID, b.Purpose)
		result = append(result, f)
	}
	return result, nil
}

type Selected struct {
	File
	Purpose string `json:"purpose"`
}

func ResolveSelected(ctx context.Context, q Reader, binding Binding, ids []string) ([]Selected, error) {
	if !ValidIDs(ids, 11) {
		return nil, ErrInvalid
	}
	byPurpose := make(map[string][]string)
	for _, id := range ids {
		var purpose string
		err := q.QueryRowContext(ctx, "SELECT purpose FROM media_files WHERE id=? AND state='ready'", id).Scan(&purpose)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrInvalid
		}
		if err != nil {
			return nil, err
		}
		if (purpose == Trade) != (binding.Purpose == Trade) {
			return nil, ErrInvalid
		}
		byPurpose[purpose] = append(byPurpose[purpose], id)
	}
	selected := make(map[string]Selected, len(ids))
	for purpose, group := range byPurpose {
		b := binding
		b.Purpose = purpose
		items, err := Resolve(ctx, q, b, group)
		if err != nil {
			return nil, err
		}
		for _, file := range items {
			selected[file.FileID] = Selected{file, purpose}
		}
	}
	result := make([]Selected, 0, len(ids))
	for _, id := range ids {
		result = append(result, selected[id])
	}
	return result, nil
}
