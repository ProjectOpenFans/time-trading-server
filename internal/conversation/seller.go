package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/auth"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sellerprofile"
)

func (s *Service) sellerCards(ctx context.Context, tx *sql.Tx, id int64, self Participant, _ time.Time) ([]Card, error) {
	if self.UserID == 0 {
		return []Card{}, nil
	}
	e, err := sellerprofile.Read(ctx, tx, id, self.UserID)
	if errors.Is(err, profile.ErrNotFound) || errors.Is(err, profile.ErrListingRequired) {
		return []Card{}, nil
	}
	if err != nil {
		return nil, err
	}
	card, err := makeCard("seller_profile", e)
	return []Card{card}, err
}

func sellerAction(ctx context.Context, tx *sql.Tx, id int64, self Participant, in ActionInput) (actionOutcome, error) {
	out := actionOutcome{Action: in.Action}
	if self.UserID <= 0 {
		return out, auth.ErrUnauthorized
	}
	switch in.Action {
	case "edit_seller_preview":
		var patch struct {
			sellerprofile.Changes
			Replace bool `json:"replace"`
		}
		if err := decodeFields(in.Data, &patch); err != nil {
			return out, err
		}
		editor, update, err := sellerprofile.Stage(ctx, tx, id, self.UserID, patch.Changes, patch.Replace)
		out.update = update
		out.After = editor
		out.Result = "previewed"
		return out, err
	case "save_seller_profile":
		if err := decodeFields(in.Data, &struct{}{}); err != nil {
			return out, err
		}
		current, err := sellerprofile.Save(ctx, tx, id, self.UserID)
		out.After = current
		out.Result = "saved"
		return out, err
	default:
		return out, ErrInvalid
	}
}

func sellerReply(id, userID int64, raw json.RawMessage, state replyState, editor sellerprofile.Editor, stale bool) (ApplyReply, error) {
	var out agent.SellerProfileEditorOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if strings.TrimSpace(out.Reply) == "" {
		return nil, agent.ErrInvalidOutput
	}
	var changes sellerprofile.Changes
	if p := out.ProfileChanges; p != nil {
		bound := append([]string{}, editor.Current.AttachmentFileIDs...)
		bound = append(bound, editor.Preview.AttachmentFileIDs...)
		var avatars []string
		for _, id := range []*string{editor.Current.AvatarFileID, editor.Preview.AvatarFileID} {
			if id != nil {
				avatars = append(avatars, *id)
			}
		}
		if p.AttachmentFileIds != nil && !state.permitsFiles(*p.AttachmentFileIds, files.Portfolio, bound) || p.AvatarFileID != nil && *p.AvatarFileID != "" && !state.permitsFiles([]string{*p.AvatarFileID}, files.Avatar, avatars) {
			return func(context.Context, *sql.Tx) (ReplyContent, error) { return ReplyContent{}, files.ErrInvalid }, nil
		}
		changes.ProfileChanges = &sellerprofile.ProfileChanges{Nickname: p.Nickname, City: p.City, Gender: p.Gender, AvatarFileID: p.AvatarFileID, Bio: p.Bio, ExpectedHourlyRateCents: p.ExpectedHourlyRateCents, TradingPreferences: p.TradingPreferences, AttachmentFileIDs: p.AttachmentFileIds}
	}
	if adj := out.RateAdjustment; adj != nil {
		if (adj.Percent == nil) == (adj.DeltaCents == nil) || (changes.ProfileChanges != nil && changes.ProfileChanges.ExpectedHourlyRateCents != nil) {
			return nil, agent.ErrInvalidOutput
		}
		value, ok := adjustedListingRate(editor.Preview.ExpectedHourlyRateCents, adj.Percent, adj.DeltaCents)
		if !ok {
			return nil, agent.ErrInvalidOutput
		}
		if changes.ProfileChanges == nil {
			changes.ProfileChanges = &sellerprofile.ProfileChanges{}
		}
		changes.ProfileChanges.ExpectedHourlyRateCents = &value
	}
	if tags := out.TagChanges; tags != nil {
		changes.TagChanges = &sellerprofile.TagChanges{}
		if tags.Add != nil {
			changes.TagChanges.Add = *tags.Add
		}
		if tags.Remove != nil {
			changes.TagChanges.Remove = *tags.Remove
		}
	}
	if out.AvailabilityChanges != nil {
		for _, item := range *out.AvailabilityChanges {
			ch := sellerprofile.AvailabilityChange{Op: item.Op, ID: item.ID, Repeat: item.Repeat}
			if item.Scope != nil {
				ch.Scope = *item.Scope
			}
			for _, field := range []struct {
				raw  *string
				dest **time.Time
			}{{item.StartAt, &ch.StartAt}, {item.EndAt, &ch.EndAt}} {
				if field.raw != nil {
					date, err := time.Parse(time.RFC3339, *field.raw)
					if err != nil {
						return nil, agent.ErrInvalidOutput
					}
					*field.dest = &date
				}
			}
			changes.AvailabilityChanges = append(changes.AvailabilityChanges, ch)
		}
	}
	if out.DateOverrides != nil {
		for _, item := range *out.DateOverrides {
			start, err := time.Parse(time.RFC3339, item.StartAt)
			if err != nil {
				return nil, agent.ErrInvalidOutput
			}
			end, err := time.Parse(time.RFC3339, item.EndAt)
			if err != nil {
				return nil, agent.ErrInvalidOutput
			}
			changes.DateOverrides = append(changes.DateOverrides, calendar.DateOverride{
				Slot: calendar.Slot{StartAt: start, EndAt: end}, State: calendar.DateState(item.State),
			})
		}
	}
	return func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
		content := ReplyContent{Text: out.Reply}
		if out.AwaitingConfirmation != nil {
			content.awaiting = *out.AwaitingConfirmation
		}
		if changes.ProfileChanges == nil && out.TagChanges == nil && out.AvailabilityChanges == nil && out.DateOverrides == nil {
			return content, nil
		}
		if stale {
			return ReplyContent{Text: "你的资料刚有变化，请核对最新预览，再告诉我要改哪一项。"}, nil
		}
		e, update, err := sellerprofile.Stage(ctx, tx, id, userID, changes, false)
		if err != nil {
			return content, err
		}
		content.StateUpdate = update
		if out.RateAdjustment != nil {
			content.Text = fmt.Sprintf("右侧的挂牌价已调为 %s。", hourlyQuote(e.Preview.ExpectedHourlyRateCents)) + out.Reply
		}
		if changes.ProfileChanges != nil {
			card, err := makeCard("seller_profile", e)
			if err != nil {
				return content, err
			}
			content.Cards = append(content.Cards, card)
		}
		if out.TagChanges != nil {
			card, err := makeCard("seller_tags", map[string]any{"current": e.Current.Tags, "preview": e.Preview.Tags})
			if err != nil {
				return content, err
			}
			content.Cards = append(content.Cards, card)
		}
		if out.AvailabilityChanges != nil || out.DateOverrides != nil {
			card, err := makeCard("seller_availability", map[string]calendar.Rules{"current": e.Current.Rules, "preview": e.Preview.Rules})
			if err != nil {
				return content, err
			}
			content.Cards = append(content.Cards, card)
		}
		return content, nil
	}, nil
}

func adjustedListingRate(base int64, percent, delta *int64) (int64, bool) {
	var change big.Int
	if percent != nil {
		change.Mul(big.NewInt(base/100), big.NewInt(*percent))
	} else {
		change.SetInt64(*delta)
	}
	change.Add(&change, big.NewInt(base))
	change.Add(&change, big.NewInt(500))
	step := big.NewInt(1000)
	change.Quo(&change, step)
	change.Mul(&change, step)
	if change.Sign() <= 0 || !change.IsInt64() {
		return 0, false
	}
	return change.Int64(), true
}

func sellerFeedback(err error) string {
	switch {
	case errors.Is(err, sellerprofile.ErrTags):
		return "请保留 1 至 20 个不同的公开标签，每个标签最多 20 个字。"
	case errors.Is(err, sellerprofile.ErrPreference):
		return "最低接单价和接单偏好属于私密信息，请将它写入私密接单偏好。"
	case errors.Is(err, sellerprofile.ErrWeeklyScope):
		return "请给出只改这一次的具体日期和起止时间。调整整组周规则时，请明确修改整组。"
	case errors.Is(err, calendar.ErrAvailabilityNotFound):
		return "找不到本人这条开放记录，请在资料面板核对时段。"
	case errors.Is(err, calendar.ErrInvalidDateOverride):
		return "请核对具体日期、起止时间，以及这一次要开放、关闭还是恢复原排班。"
	case errors.Is(err, calendar.ErrInvalidRequest):
		return "请核对开放时段的起止时间、重复方式和修改范围。"
	}
	return ""
}
