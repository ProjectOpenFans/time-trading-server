package apiconsole

import (
	"context"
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
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
)

//go:embed test-seed.json
var testSeedJSON string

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
	TradingPreferences []string           `json:"trading_preferences"`
	Availabilities     []seedAvailability `json:"availabilities"`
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
		Request         string    `json:"request"`
		Buyer           string    `json:"buyer"`
		Seller          string    `json:"seller"`
		Title           string    `json:"title"`
		PriceCents      int64     `json:"price_cents"`
		Slot            seedSlot  `json:"slot"`
		SellerOfferSlot *seedSlot `json:"seller_offer_slot"`
		Finalized       bool      `json:"finalized"`
		Paid            bool      `json:"paid"`
		Cancelled       bool      `json:"cancelled"`
	} `json:"bookings"`
	BuyRequests []struct {
		Key         string           `json:"key"`
		Buyer       string           `json:"buyer"`
		Target      string           `json:"target"`
		Fields      buyrequest.Patch `json:"fields"`
		TimeWindows []seedSlot       `json:"time_windows"`
		Published   bool             `json:"published"`
	} `json:"buy_requests"`
}

func seedTestData(ctx context.Context, db *sql.DB, accounts *auth.Service, profiles *profile.Service, calendars *calendar.Service, bookings *booking.Service, requests *buyrequest.Service, conversations *conversation.Service) (pageData, error) {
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
	examples := pageData{Password: seed.Password, LLMExamples: seed.LLMExamples}
	userIDs := make(map[string]int64)
	for _, account := range seed.Accounts {
		if account.Key == "" || userIDs[account.Key] != 0 {
			return pageData{}, fmt.Errorf("missing or duplicate test account key %q", account.Key)
		}
		session, err := accounts.Register(ctx, auth.Registration{
			Credentials: auth.Credentials{Email: account.Email, Password: seed.Password},
			Identity:    account.Profile,
		})
		if err != nil {
			return pageData{}, fmt.Errorf("register %s: %w", account.Key, err)
		}
		if err := accounts.Logout(ctx, session.Token); err != nil {
			return pageData{}, fmt.Errorf("close registration session for %s: %w", account.Key, err)
		}
		id := session.User.ID
		if listing := account.Listing; listing != nil {
			input := profile.ListingInput{ListingFields: listing.ListingFields, TradingPreferences: listing.TradingPreferences}
			for _, slot := range listing.Availabilities {
				input.Availabilities = append(input.Availabilities, calendar.AvailabilityInput{
					Slot: slot.relativeTo(now), Repeat: slot.Repeat,
				})
			}
			if _, err := profiles.CreateListing(ctx, id, input); err != nil {
				return pageData{}, fmt.Errorf("create listing for %s: %w", account.Key, err)
			}
		}
		userIDs[account.Key] = id
		examples.Accounts = append(examples.Accounts, session.User)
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
		}
	}
	for _, sample := range seed.Bookings {
		buyer, seller := userIDs[sample.Buyer], userIDs[sample.Seller]
		if buyer == 0 || seller == 0 {
			return pageData{}, fmt.Errorf("unknown participant in test booking %q", sample.Title)
		}
		input := booking.Input{
			BuyRequestID: published[sample.Request], SellerID: seller,
			Terms: booking.Terms{
				Slot: sample.Slot.relativeTo(now), Title: sample.Title, PriceCents: sample.PriceCents,
			},
		}
		b, err := bookings.Create(ctx, buyer, input)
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
		examples.Bookings = append(examples.Bookings, b.Summary)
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
		if err := history.create(ctx, db, userIDs, now); err != nil {
			return pageData{}, fmt.Errorf("seed trade %q: %w", history.Title, err)
		}
	}
	if conversations != nil {
		for _, b := range examples.Bookings {
			if b.ChatConversationID != nil {
				_, err := conversations.Send(ctx, conversation.Actor{UserID: b.SellerID}, *b.ChatConversationID, conversation.SendInput{ClientMessageID: "meeting-point", Text: "准备好了，我们按合同约定的时间见。"})
				if err != nil {
					return pageData{}, err
				}
			}
		}
		catalog, err := agent.LoadCatalog(agent.NewRegistry(profiles, time.Now))
		if err != nil {
			return pageData{}, err
		}
		for _, sample := range seed.Conversations {
			example, err := sample.create(ctx, conversations, requests, userIDs, catalog, now)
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
