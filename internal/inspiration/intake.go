package inspiration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
)

type Intake struct {
	Text          string   `json:"text"`
	SuggestedTags []string `json:"suggested_tags"`
	Question      string   `json:"question,omitempty"`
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

func (s *Service) StartListing(ctx context.Context, userID int64, input agent.ListingIntakeInput) (Intake, error) {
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
	out, err := s.client.ListingIntake(ctx, input)
	if err != nil {
		return Intake{}, err
	}
	result := Intake{Text: input.Text, SuggestedTags: out.Tags}
	if len(out.Tags) == 0 {
		result.Question = "你会什么，或者别人常找你帮什么忙？"
		return result, nil
	}
	tags, err := profile.NormalizeTags(out.Tags)
	if err != nil {
		return Intake{}, fmt.Errorf("%w: invalid suggested tags", agent.ErrInvalidOutput)
	}
	for _, tag := range tags {
		if !strings.Contains(input.Text, tag) && !strings.Contains(supplement, tag) {
			return Intake{}, fmt.Errorf("%w: suggested tag missing from seller's words", agent.ErrInvalidOutput)
		}
	}
	result.SuggestedTags = tags
	return result, nil
}

func (s *Service) ValueListing(ctx context.Context, userID int64, input agent.HourlyValuationInput) (agent.HourlyValuationOutput, error) {
	tags, err := profile.NormalizeTags(input.Tags)
	if err != nil {
		return agent.HourlyValuationOutput{}, err
	}
	if err := s.beforeListing(ctx, userID); err != nil {
		return agent.HourlyValuationOutput{}, err
	}
	return s.client.HourlyValuation(ctx, agent.HourlyValuationInput{Tags: tags})
}
