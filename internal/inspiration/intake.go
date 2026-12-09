package inspiration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/discovery"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
)

type IntakeRequest struct {
	Text       string  `json:"text"`
	Supplement *string `json:"supplement,omitempty"`
}

type Intake struct {
	Prefill       *ListingPrefill `json:"prefill,omitempty"`
	Text          string          `json:"text"`
	SuggestedTags []string        `json:"suggested_tags"`
	Question      string          `json:"question,omitempty"`
}

func (s *Service) beforeListing(ctx context.Context, userID int64) error {
	if userID > 0 {
		err := s.profiles.RequireListing(ctx, userID)
		if err == nil {
			return profile.ErrAlreadyListed
		}
		if !errors.Is(err, profile.ErrListingRequired) {
			return err
		}
	}
	if s.client == nil {
		return llm.ErrNotConfigured
	}
	return nil
}

func (s *Service) StartListing(ctx context.Context, userID int64, input IntakeRequest) (Intake, error) {
	if strings.TrimSpace(input.Text) == "" || utf8.RuneCountInString(input.Text) > 2000 {
		return Intake{}, ErrInvalidRequest
	}
	var supplement string
	if input.Supplement != nil {
		supplement = *input.Supplement
		if strings.TrimSpace(supplement) == "" || utf8.RuneCountInString(supplement) > 2000 {
			return Intake{}, ErrInvalidRequest
		}
	}
	if err := s.beforeListing(ctx, userID); err != nil {
		return Intake{}, err
	}
	now := s.now().In(beijing)
	clock := now.Format("2006-01-02T15:04:05-07:00") + "。" + calendar.BeijingDateReference(now)
	out, err := s.client.ListingIntake(ctx, agent.ListingIntakeInput{Text: input.Text, Supplement: input.Supplement, ServerTime: &clock})
	if err != nil {
		return Intake{}, err
	}
	prefill, err := listingPrefill(out, now)
	if err != nil {
		return Intake{}, err
	}
	result := Intake{Text: input.Text, SuggestedTags: out.Tags, Prefill: prefill}
	if len(out.Tags) == 0 {
		result.Question = "你会什么，或者别人常找你帮什么忙？"
		if out.Question != nil && strings.TrimSpace(*out.Question) != "" {
			result.Question = strings.TrimSpace(*out.Question)
		}
		return result, nil
	}
	tags, err := profile.NormalizeTags(out.Tags)
	if err != nil {
		return Intake{}, fmt.Errorf("%w: invalid suggested tags", agent.ErrInvalidOutput)
	}
	for _, tag := range tags {
		if profile.IsTradingPreference(tag) || (!strings.Contains(input.Text, tag) && !strings.Contains(supplement, tag)) {
			return Intake{}, fmt.Errorf("%w: invalid public tag from seller intake", agent.ErrInvalidOutput)
		}
	}
	result.SuggestedTags = tags
	return result, nil
}

func (s *Service) ValueListing(ctx context.Context, userID int64, input agent.HourlyValuationInput) (discovery.Valuation, error) {
	tags, err := profile.NormalizeTags(input.Tags)
	if err != nil {
		return discovery.Valuation{}, err
	}
	var city string
	if input.City != nil {
		city = strings.TrimSpace(*input.City)
		if utf8.RuneCountInString(city) > 40 || strings.ContainsAny(city, "\r\n\x00") {
			return discovery.Valuation{}, ErrInvalidRequest
		}
	}
	if err := s.beforeListing(ctx, userID); err != nil {
		return discovery.Valuation{}, err
	}
	if city == "" && userID > 0 {
		seller, err := s.profiles.GetByUserID(ctx, userID)
		if err != nil && !errors.Is(err, profile.ErrNotFound) {
			return discovery.Valuation{}, err
		}
		city = seller.City
	}
	return s.client.ValueTags(ctx, tags, city)
}
