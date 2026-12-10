package profile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/discovery"
	"time-trading-server/internal/files"
	"time-trading-server/internal/tradeprice"
)

var (
	ErrListingRequired = errors.New("first listing required")
	ErrAlreadyListed   = errors.New("first listing already completed")
)

type ListingFieldError string

func (e ListingFieldError) Error() string { return string(e) }

const (
	ErrListingTags         ListingFieldError = "tags"
	ErrListingRate         ListingFieldError = "expected_hourly_rate_cents"
	ErrListingAvailability ListingFieldError = "availabilities"
	ErrListingBio          ListingFieldError = "bio"
	ErrListingAttachments  ListingFieldError = "attachment_file_ids"
	ErrListingPreferences  ListingFieldError = "trading_preferences"
)

type ListingFields struct {
	Tags                    []string `json:"tags"`
	Bio                     string   `json:"bio"`
	ExpectedHourlyRateCents *int64   `json:"expected_hourly_rate_cents,omitempty"`
}

type ListingInput struct {
	ListingFields
	AttachmentFileIDs  []string                     `json:"attachment_file_ids"`
	TradingPreferences []string                     `json:"trading_preferences"`
	Availabilities     []calendar.AvailabilityInput `json:"availabilities"`
}

type Listing struct {
	ListingFields
	ValuationStatus    string               `json:"valuation_status"`
	HourlyValuation    *discovery.Valuation `json:"hourly_valuation,omitempty"`
	Attachments        []files.File         `json:"attachments"`
	TradingPreferences []string             `json:"trading_preferences"`
	FirstListedAt      time.Time            `json:"first_listed_at"`
	UpdatedAt          time.Time            `json:"updated_at"`
}

type ListingPatch struct {
	Tags                    *[]string `json:"tags"`
	Bio                     *string   `json:"bio"`
	AttachmentFileIDs       *[]string `json:"attachment_file_ids"`
	TradingPreferences      *[]string `json:"trading_preferences"`
	ExpectedHourlyRateCents *int64    `json:"expected_hourly_rate_cents"`
}

type listingChanges struct {
	tags        []string
	bio         *string
	attachments *string
	preferences *string
	rate        *int64
}

func NormalizeTags(input []string) ([]string, error) {
	if len(input) < 1 || len(input) > 20 {
		return nil, ErrListingTags
	}
	tags := make([]string, 0, len(input))
	seen := make(map[string]bool, len(input))
	for _, tag := range input {
		if hasForbiddenText(tag) {
			return nil, ErrListingTags
		}
		tag = strings.TrimSpace(tag)
		if tag == "" || utf8.RuneCountInString(tag) > 20 || seen[tag] {
			return nil, ErrListingTags
		}
		seen[tag] = true
		tags = append(tags, tag)
	}
	return tags, nil
}

func encodeListingItems(input []string, field ListingFieldError) (*string, error) {
	items := make([]string, 0, len(input))
	for _, item := range input {
		if hasForbiddenText(item) {
			return nil, field
		}
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, field
		}
		items = append(items, item)
	}
	raw, err := json.Marshal(items)
	return new(string(raw)), err
}

func (p ListingPatch) normalize(ctx context.Context, tx *sql.Tx, userID int64) (listingChanges, error) {
	var c listingChanges
	var err error
	if p.Tags != nil {
		c.tags, err = NormalizeTags(*p.Tags)
		if err != nil {
			return c, err
		}
	}
	if p.Bio != nil {
		bio := strings.TrimSpace(*p.Bio)
		if hasForbiddenText(*p.Bio) || utf8.RuneCountInString(bio) > 20 {
			return c, ErrListingBio
		}
		c.bio = &bio
	}
	if p.AttachmentFileIDs != nil {
		items, err := files.Resolve(ctx, tx, files.Binding{UserID: userID, Purpose: files.Portfolio}, *p.AttachmentFileIDs)
		if errors.Is(err, files.ErrInvalid) {
			return c, ErrListingAttachments
		}
		if err != nil {
			return c, err
		}
		raw, err := json.Marshal(items)
		if err != nil {
			return c, err
		}
		c.attachments = new(string(raw))
	}
	if p.TradingPreferences != nil {
		c.preferences, err = encodeListingItems(*p.TradingPreferences, ErrListingPreferences)
		if err != nil {
			return c, err
		}
	}
	if rate := p.ExpectedHourlyRateCents; rate != nil && !tradeprice.ValidRate(*rate) {
		return c, ErrListingRate
	}
	c.rate = p.ExpectedHourlyRateCents
	return c, nil
}

func (s *Service) CreateListing(ctx context.Context, userID int64, input ListingInput) (Listing, error) {
	if input.ExpectedHourlyRateCents == nil {
		return Listing{}, ErrListingRate
	}
	if len(input.Availabilities) == 0 {
		return Listing{}, ErrListingAvailability
	}
	edits := make([]calendar.Edit, len(input.Availabilities))
	for i := range input.Availabilities {
		edits[i].After = &input.Availabilities[i]
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Listing{}, err
	}
	defer tx.Rollback()
	now := s.now()
	if err := touchPublicProfile(ctx, tx, userID, now); err != nil {
		return Listing{}, err
	}
	changes, err := (ListingPatch{
		Tags: &input.Tags, Bio: &input.Bio, AttachmentFileIDs: &input.AttachmentFileIDs,
		TradingPreferences: &input.TradingPreferences, ExpectedHourlyRateCents: input.ExpectedHourlyRateCents,
	}).normalize(ctx, tx, userID)
	if err != nil {
		return Listing{}, err
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO seller_listings (user_id, first_listed_at, updated_at, bio, attachments, trading_preferences, expected_hourly_rate_cents)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(user_id) DO NOTHING
	`, userID, now.UnixMicro(), now.UnixMicro(), changes.bio, changes.attachments, changes.preferences, changes.rate)
	if err != nil {
		return Listing{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Listing{}, err
	}
	if count == 0 {
		return Listing{}, ErrAlreadyListed
	}
	if err := replaceTags(ctx, tx, userID, changes.tags); err != nil {
		return Listing{}, err
	}
	if err := calendar.ApplyEdits(ctx, tx, userID, edits, nil, now); err != nil {
		if errors.Is(err, calendar.ErrInvalidRequest) {
			return Listing{}, ErrListingAvailability
		}
		return Listing{}, err
	}
	open, err := calendar.HasFutureAvailability(ctx, tx, userID, now)
	if err != nil {
		return Listing{}, err
	}
	if !open {
		return Listing{}, ErrListingAvailability
	}
	if err := discovery.QueueCard(ctx, tx, userID); err != nil {
		return Listing{}, err
	}
	if err := discovery.QueueValuation(ctx, tx, userID); err != nil {
		return Listing{}, err
	}
	return commitListing(ctx, tx, userID)
}

func (s *Service) GetListing(ctx context.Context, userID int64) (Listing, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Listing{}, err
	}
	defer tx.Rollback()
	return commitListing(ctx, tx, userID)
}

func (s *Service) UpdateListing(ctx context.Context, userID int64, patch ListingPatch) (Listing, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Listing{}, err
	}
	defer tx.Rollback()
	if err := UpdateListingInTx(ctx, tx, userID, patch, s.now()); err != nil {
		return Listing{}, err
	}
	return commitListing(ctx, tx, userID)
}

func UpdateSellerInTx(ctx context.Context, tx *sql.Tx, userID int64, identity *Identity, listing ListingPatch, now time.Time) error {
	if identity != nil {
		if err := writeIdentity(ctx, tx, userID, *identity, now); err != nil {
			return err
		}
	}
	if listing != (ListingPatch{}) {
		return UpdateListingInTx(ctx, tx, userID, listing, now)
	}
	if identity != nil {
		return discovery.QueueValuation(ctx, tx, userID)
	}
	return nil
}

func UpdateListingInTx(ctx context.Context, tx *sql.Tx, userID int64, patch ListingPatch, now time.Time) error {
	changes, err := patch.normalize(ctx, tx, userID)
	if err != nil {
		return err
	}
	return applyListingChanges(ctx, tx, userID, changes, now)
}

func (s *Service) RequireListing(ctx context.Context, userID int64) error {
	var listed bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM seller_listings WHERE user_id=?)", userID).Scan(&listed)
	if err != nil {
		return err
	}
	if !listed {
		return ErrListingRequired
	}
	return nil
}

func (p ListingPatch) Normalized(ctx context.Context, tx *sql.Tx, userID int64) (ListingPatch, error) {
	changes, err := p.normalize(ctx, tx, userID)
	if err != nil {
		return ListingPatch{}, err
	}
	p.Bio = changes.bio
	if changes.preferences != nil {
		var items []string
		if err := json.Unmarshal([]byte(*changes.preferences), &items); err != nil {
			return ListingPatch{}, err
		}
		p.TradingPreferences = &items
	}
	return p, nil
}
