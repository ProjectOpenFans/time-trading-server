package apiconsole

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/discovery"
	"time-trading-server/internal/files"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/testfixture/brokerdeal"
	"time-trading-server/internal/trademanagement"
)

//go:embed test-seed.json
var testSeedJSON string

//go:embed fixtures/landscape.png
var exampleImage []byte

type seedSlot struct {
	DaysAhead   int `json:"days_ahead"`
	StartHour   int `json:"start_hour"`
	StartMinute int `json:"start_minute"`
	EndHour     int `json:"end_hour"`
	EndMinute   int `json:"end_minute"`
}

type seedAvailability struct {
	seedSlot
	Repeat string `json:"repeat"`
}

type seedListing struct {
	profile.ListingFields
	CardScore          *discovery.CardScore `json:"card_score"`
	HourlyValuation    *discovery.Valuation `json:"hourly_valuation"`
	AttachmentFileIDs  []string             `json:"attachment_file_ids"`
	TradingPreferences []string             `json:"trading_preferences"`
	Availabilities     []seedAvailability   `json:"availabilities"`
	DateOverrides      []struct {
		seedSlot
		State calendar.DateState `json:"state"`
	} `json:"date_overrides"`
}

func (s seedSlot) relativeTo(now time.Time) calendar.Slot {
	year, month, day := now.Date()
	return calendar.Slot{
		StartAt: time.Date(year, month, day+s.DaysAhead, s.StartHour, s.StartMinute, 0, 0, now.Location()),
		EndAt:   time.Date(year, month, day+s.DaysAhead, s.EndHour, s.EndMinute, 0, 0, now.Location()),
	}
}

type requestExample struct {
	Label string          `json:"label"`
	Path  string          `json:"path"`
	Body  json.RawMessage `json:"body"`
}

type llmExample struct {
	Label      string                     `json:"label"`
	Prompt     string                     `json:"prompt"`
	System     string                     `json:"system,omitempty"`
	ImageURL   string                     `json:"image_url,omitempty"`
	Model      string                     `json:"model,omitempty"`
	Format     string                     `json:"format,omitempty"`
	Tools      []llm.Tool                 `json:"tools,omitempty"`
	ToolChoice string                     `json:"tool_choice,omitempty"`
	ExtraBody  map[string]json.RawMessage `json:"extra_body,omitempty"`
}

type testSeed struct {
	HomeExamples    []requestExample `json:"home_examples"`
	ProfileExamples []requestExample `json:"profile_examples"`
	Files           []struct {
		ID      string `json:"id"`
		Owner   string `json:"owner"`
		Purpose string `json:"purpose"`
		Name    string `json:"name"`
	} `json:"files"`
	DiscoveryFits []struct {
		Viewer string `json:"viewer"`
		Seller string `json:"seller"`
		Fit    int64  `json:"fit"`
	} `json:"discovery_fits"`
	TradeHistory  []tradeHistory     `json:"trade_history"`
	Conversations []seedConversation `json:"conversations"`
	Password      string             `json:"password"`
	LLMExamples   []llmExample       `json:"llm_examples"`
	Accounts      []struct {
		Key     string           `json:"key"`
		Email   string           `json:"email"`
		Profile profile.Identity `json:"profile"`
		Listing *seedListing     `json:"listing"`
	} `json:"accounts"`
	Bookings []struct {
		Key             string                  `json:"key"`
		Request         string                  `json:"request"`
		Buyer           string                  `json:"buyer"`
		Seller          string                  `json:"seller"`
		Title           string                  `json:"title"`
		PriceCents      int64                   `json:"price_cents"`
		Slot            seedSlot                `json:"slot"`
		Transcript      []booking.BrokerMessage `json:"transcript"`
		SellerOfferSlot *seedSlot               `json:"seller_offer_slot"`
		Finalized       bool                    `json:"finalized"`
		Paid            bool                    `json:"paid"`
		Cancelled       bool                    `json:"cancelled"`
	} `json:"bookings"`
	BuyRequests []struct {
		Key            string           `json:"key"`
		Buyer          string           `json:"buyer"`
		Target         string           `json:"target"`
		Fields         buyrequest.Patch `json:"fields"`
		TimeWindows    []seedSlot       `json:"time_windows"`
		Published      bool             `json:"published"`
		MatchingAction string           `json:"matching_action"`
		Outcome        *struct {
			Reason     string
			Blocker    string
			Suggestion string
		} `json:"outcome"`
	} `json:"buy_requests"`
}

func seedTestData(ctx context.Context, db *sql.DB, accounts *auth.Service, profiles *profile.Service, calendars *calendar.Service, bookings *booking.Service, requests *buyrequest.Service, conversations *conversation.Service, store *files.COS) (pageData, error) {
	var seed testSeed
	decoder := json.NewDecoder(strings.NewReader(testSeedJSON))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&seed); err != nil {
		return pageData{}, fmt.Errorf("read test-seed.json: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return pageData{}, fmt.Errorf("read test-seed.json: unexpected trailing data")
	}
	now := time.Now().In(time.FixedZone("北京时间", 8*60*60))
	examples := pageData{Password: seed.Password, LLMExamples: seed.LLMExamples, HomeExamples: seed.HomeExamples, ProfileExamples: seed.ProfileExamples}
	userIDs := make(map[string]int64)
	emails := make(map[string]string)
	for _, account := range seed.Accounts {
		if account.Key == "" || userIDs[account.Key] != 0 {
			return pageData{}, fmt.Errorf("missing or duplicate test account key %q", account.Key)
		}
		identity := account.Profile
		identity.AvatarFileID = nil
		session, err := accounts.Register(ctx, auth.Registration{
			Credentials: auth.Credentials{Email: account.Email, Password: seed.Password},
			Identity:    identity,
		})
		if err != nil {
			return pageData{}, fmt.Errorf("register %s: %w", account.Key, err)
		}
		if err := accounts.Logout(ctx, session.Token); err != nil {
			return pageData{}, fmt.Errorf("close registration session for %s: %w", account.Key, err)
		}
		id := session.User.ID
		for _, f := range seed.Files {
			if f.Owner != account.Key {
				continue
			}
			key := "console/" + rand.Text()
			if store != nil {
				if err := store.PutExample(ctx, key, exampleImage); err != nil {
					return pageData{}, fmt.Errorf("seed example file: %w", err)
				}
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO media_files(id,object_key,owner_id,purpose,name,content_type,size_bytes,state,created_at)
			  VALUES(?,?,?,?,?,'image/png',?,'ready',?)`, f.ID, key, id, f.Purpose, f.Name, len(exampleImage), now.Unix()); err != nil {
				return pageData{}, err
			}
		}
		if account.Profile.AvatarFileID != nil {
			if _, err := profiles.Update(ctx, id, account.Profile); err != nil {
				return pageData{}, err
			}
		}
		if listing := account.Listing; listing != nil {
			input := profile.ListingInput{ListingFields: listing.ListingFields, AttachmentFileIDs: listing.AttachmentFileIDs, TradingPreferences: listing.TradingPreferences}
			for _, slot := range listing.Availabilities {
				input.Availabilities = append(input.Availabilities, calendar.AvailabilityInput{
					Slot: slot.relativeTo(now), Repeat: slot.Repeat,
				})
			}
			if _, err := profiles.CreateListing(ctx, id, input); err != nil {
				return pageData{}, fmt.Errorf("create listing for %s: %w", account.Key, err)
			}
			if err := seedDiscoveryScores(ctx, db, id, listing); err != nil {
				return pageData{}, err
			}
		}
		userIDs[account.Key] = id
		emails[account.Key] = account.Email
		examples.Accounts = append(examples.Accounts, session.User)
	}

	for _, f := range seed.DiscoveryFits {
		_, err := db.ExecContext(ctx, `INSERT INTO discovery_fits(viewer_id,seller_id,viewer_revision,seller_revision,fit)
			VALUES(?,?,(SELECT card_revision FROM seller_listings WHERE user_id=?),
			    (SELECT card_revision FROM seller_listings WHERE user_id=?),?)`,
			userIDs[f.Viewer], userIDs[f.Seller], userIDs[f.Viewer], userIDs[f.Seller], f.Fit)
		if err != nil {
			return pageData{}, err
		}
	}
	published := make(map[string]int64)
	for _, sample := range seed.BuyRequests {
		owner := buyrequest.Owner{UserID: userIDs[sample.Buyer]}
		if owner.UserID == 0 {
			return pageData{}, fmt.Errorf("unknown buy request owner %q", sample.Buyer)
		}
		patch := sample.Fields
		if sample.Target != "" {
			target := userIDs[sample.Target]
			if target == 0 {
				return pageData{}, fmt.Errorf("unknown buy request target %q", sample.Target)
			}
			patch.TargetUserID = buyrequest.Set(&target)
		}
		windows := make([]calendar.Slot, 0, len(sample.TimeWindows))
		for _, slot := range sample.TimeWindows {
			windows = append(windows, slot.relativeTo(now))
		}
		patch.TimeWindows = buyrequest.Set(windows)
		request, _, err := requests.Create(ctx, owner, patch)
		if err != nil {
			return pageData{}, fmt.Errorf("seed buy request: %w", err)
		}
		if sample.Published {
			if sample.Key == "" || published[sample.Key] != 0 {
				return pageData{}, fmt.Errorf("missing or duplicate publication key %q", sample.Key)
			}
			published[sample.Key] = request.ID
			if _, err := requests.Publish(ctx, owner, request.ID); err != nil {
				return pageData{}, fmt.Errorf("publish seed buy request: %w", err)
			}
			kind := "开放"
			if sample.Target != "" {
				kind = "定向"
			}
			examples.MatchingExamples = append(examples.MatchingExamples, matchingExample{request.ID, request.Title, emails[sample.Buyer], kind})
			if sample.MatchingAction != "" {
				trades := trademanagement.New(db)
				d, err := trades.Detail(ctx, owner.UserID, request.ID)
				if err != nil {
					return pageData{}, err
				}
				switch sample.MatchingAction {
				case "stop":
					_, err = trades.UpdateMatching(ctx, owner.UserID, request.ID, d.BuyRequest.Revision, true, []int64{})
				case "cancel":
					_, err = trades.CancelRequest(ctx, owner.UserID, request.ID, d.BuyRequest.Revision, []int64{})
				default:
					return pageData{}, fmt.Errorf("unknown matching action %q", sample.MatchingAction)
				}
				if err != nil {
					return pageData{}, err
				}
			}
			if outcome := sample.Outcome; outcome != nil {
				closeReason := "no_match"
				if outcome.Reason == "a2a_failed" {
					closeReason = outcome.Reason
				}
				_, err := db.ExecContext(ctx, `UPDATE buy_request_publications SET matching_closed_at=published_at,matching_close_reason=?,ended_at=published_at,end_reason=?,end_stage='matching',feedback_blocker=?,feedback_suggestion=?,revision=revision+1 WHERE buy_request_id=?`, closeReason, outcome.Reason, outcome.Blocker, outcome.Suggestion, request.ID)
				if err != nil {
					return pageData{}, err
				}
			}
		}
	}
	bookingSamples := make(map[string]booking.Booking)
	for _, sample := range seed.Bookings {
		buyer, seller := userIDs[sample.Buyer], userIDs[sample.Seller]
		if buyer == 0 || seller == 0 {
			return pageData{}, fmt.Errorf("unknown participant in test booking %q", sample.Title)
		}
		at := time.Now()
		for i := range sample.Transcript {
			sample.Transcript[i].At = at
		}
		b, err := brokerdeal.Record(ctx, db, bookings, at, buyer, seller, published[sample.Request], sample.Slot.relativeTo(now), sample.Title, sample.PriceCents, sample.Transcript...)
		if err != nil {
			return pageData{}, fmt.Errorf("create test booking %q: %w", sample.Title, err)
		}
		if sample.Cancelled {
			b, err = bookings.Cancel(ctx, seller, b.ID, b.Version)
			if err != nil {
				return pageData{}, err
			}
		}
		recipient := seller
		if sample.SellerOfferSlot != nil {
			terms := b.Versions[len(b.Versions)-1].Terms.VersionInput
			terms.Slot = sample.SellerOfferSlot.relativeTo(now)
			b, err = bookings.Propose(ctx, seller, b.ID, b.Version, b.LatestOffer.OfferNo, terms)
			if err != nil {
				return pageData{}, fmt.Errorf("reschedule test booking %q: %w", sample.Title, err)
			}
			recipient = buyer
		}
		if sample.Finalized {
			if sample.SellerOfferSlot == nil {
				b, err = bookings.Sign(ctx, buyer, b.ID, b.Version, b.LatestOffer.OfferNo)
				if err != nil {
					return pageData{}, fmt.Errorf("buyer accepts %q: %w", sample.Title, err)
				}
			}
			b, err = bookings.Sign(ctx, recipient, b.ID, b.Version, b.LatestOffer.OfferNo)
			if err != nil {
				return pageData{}, fmt.Errorf("accept test booking %q: %w", sample.Title, err)
			}
		}
		if sample.Paid {
			b, err = bookings.ConfirmPayment(ctx, buyer, b.ID, b.Version)
			if err != nil {
				return pageData{}, fmt.Errorf("pay test booking %q: %w", sample.Title, err)
			}
		}
		if sample.Key != "" {
			if _, exists := bookingSamples[sample.Key]; exists {
				return pageData{}, fmt.Errorf("duplicate booking key %q", sample.Key)
			}
			bookingSamples[sample.Key] = b
		}
		examples.Bookings = append(examples.Bookings, b.Summary)
	}
	for _, id := range published {
		if _, err := db.ExecContext(ctx, `UPDATE matching_scans SET state='done',started_at=due_at WHERE buy_request_id=?1 AND round='initial' AND state='pending'
			AND EXISTS(SELECT 1 FROM bookings WHERE buy_request_id=?1)`, id); err != nil {
			return pageData{}, err
		}
	}
	for _, account := range seed.Accounts {
		if account.Listing == nil {
			continue
		}
		for _, d := range account.Listing.DateOverrides {
			change := calendar.DateOverride{Slot: d.relativeTo(now), State: d.State}
			if err := calendars.SetDateOverride(ctx, userIDs[account.Key], change); err != nil {
				return pageData{}, fmt.Errorf("set date override for %s: %w", account.Key, err)
			}
		}
	}
	for _, history := range seed.TradeHistory {
		id, err := history.create(ctx, db, userIDs, now)
		if err != nil {
			return pageData{}, fmt.Errorf("seed trade %q: %w", history.Title, err)
		}
		if err := finishHistoricalMatching(ctx, db, id); err != nil {
			return pageData{}, err
		}
		if history.Result == "no_match" || history.Result == "a2a_failed" {
			examples.MatchingExamples = append(examples.MatchingExamples, matchingExample{id, history.Title, emails[history.Buyer], "开放"})
		}
	}
	if conversations != nil {
		catalog, err := agent.LoadCatalog(agent.NewRegistry(profiles, time.Now))
		if err != nil {
			return pageData{}, err
		}
		for _, sample := range seed.Conversations {
			example, err := sample.create(ctx, conversations, requests, userIDs, bookingSamples, catalog, now)
			if err != nil {
				return pageData{}, fmt.Errorf("seed %s conversation for %s: %w", sample.Scene, sample.Owner, err)
			}
			if sample.Scene != conversation.TimeListing {
				examples.Conversations = append(examples.Conversations, example)
			}
		}
	}
	return examples, nil
}

func seedDiscoveryScores(ctx context.Context, db *sql.DB, userID int64, l *seedListing) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if c := l.CardScore; c != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE seller_listings SET look_score=?,clear_score=?,lane=? WHERE user_id=?`, c.Look, c.Clear, c.Lane, userID); err != nil {
			return err
		}
	}
	if q := l.HourlyValuation; q != nil {
		suggestions, err := json.Marshal(append([]string{}, q.TagSuggestions...))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE seller_listings SET suggested_hourly_rate_cents=?,valuation_explanation=?,valuation_tag_suggestions=? WHERE user_id=?`,
			q.SuggestedHourlyRateCents, q.Explanation, string(suggestions), userID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM discovery_jobs WHERE seller_id=? AND ((kind='card' AND ?) OR (kind='valuation' AND ?))`,
		userID, l.CardScore != nil, l.HourlyValuation != nil); err != nil {
		return err
	}
	return tx.Commit()
}
