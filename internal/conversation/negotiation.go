package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
)

const draftPatch = "contract_draft_patch"

func (d *DraftContext) canonical() (string, error) {
	if d == nil {
		return "", nil
	}
	if d.BaseVersionNo < 1 || d.Changes == nil {
		return "", ErrInvalid
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return "", ErrInvalid
	}
	var value map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return "", ErrInvalid
	}
	raw, err = json.Marshal(value)
	return string(raw), err
}

func (d *DraftContext) terms(b booking.Detail) (booking.ContractTerms, error) {
	base := b.Contract.Versions[len(b.Contract.Versions)-1]
	if d == nil {
		return base.Terms, nil
	}
	if b.Status != booking.Negotiating {
		return booking.ContractTerms{}, booking.ErrInvalidBookingState
	}
	if d.BaseVersionNo != base.VersionNo {
		return booking.ContractTerms{}, booking.ErrVersionConflict
	}
	return base.Terms.WithChanges(d.Changes)
}

func (s *Service) negotiationDetail(ctx context.Context, tx *sql.Tx, actor Actor, id int64, at time.Time) (booking.Detail, error) {
	var bookingID int64
	if err := tx.QueryRowContext(ctx, "SELECT booking_id FROM booking_conversations WHERE conversation_id=?", id).Scan(&bookingID); err != nil {
		return booking.Detail{}, err
	}
	return s.bookings.ReadDetail(ctx, tx, actor.UserID, bookingID, at)
}

func prepareNegotiation(ctx context.Context, runtime *agent.Runtime, actor Actor, id int64, m Message, state replyState, history []json.RawMessage) (ApplyReply, error) {
	b := state.booking
	terms, err := m.draft.terms(*b)
	if err != nil {
		return nil, ErrRetrySuperseded
	}
	if err := terms.ResolveFiles(ctx, state.service.db, actor.UserID, b.ID); err != nil {
		return nil, err
	}
	facts, err := json.Marshal(map[string]any{
		"booking_id": b.ID, "role": b.Role, "status": b.Status, "buyer": b.Buyer, "seller": b.Seller,
		"contract": b.Contract, "private_draft": terms, "next_deadline": b.NextDeadline, "waiting_for": b.WaitingFor,
		"payment": b.Payment, "actions": b.Actions, "timeline": b.Timeline, "server_time": b.ServerTime,
	})
	if err != nil {
		return nil, err
	}
	identity := agent.Actor{UserID: actor.UserID}
	result, err := runtime.RunWithSnapshot(ctx, "booking-negotiation", identity, history, facts, m.Text, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Reply   string               `json:"reply"`
		Changes booking.DraftChanges `json:"changes"`
	}
	if err := json.Unmarshal(result.Output.JSON, &out); err != nil {
		return nil, err
	}
	if strings.TrimSpace(out.Reply) == "" {
		return nil, agent.ErrInvalidOutput
	}
	content := ReplyContent{Text: out.Reply}
	if len(out.Changes) > 0 {
		if b.Status != booking.Negotiating {
			return state.textReply(actor, id, "合同已经定稿。你可以继续询问最终条款和付款期限。"), nil
		}
		if string(out.Changes["location"]) == `""` {
			out.Changes["location"] = json.RawMessage("null")
		}
		proposed, err := terms.WithChanges(out.Changes)
		if err != nil {
			return nil, agent.ErrInvalidOutput
		}
		for _, fileID := range proposed.AttachmentFileIDs {
			allowed := slices.Contains(terms.AttachmentFileIDs, fileID)
			for _, v := range b.Contract.Versions {
				allowed = allowed || slices.Contains(v.Terms.AttachmentFileIDs, fileID)
			}
			if !allowed {
				return nil, agent.ErrInvalidOutput
			}
		}
		if !reflect.DeepEqual(terms.VersionInput, proposed.VersionInput) {
			card, err := makeCard(draftPatch, DraftContext{BaseVersionNo: b.Contract.CurrentVersionNo, Changes: out.Changes})
			if err != nil {
				return nil, err
			}
			content.Cards = []Card{card}
		}
	}
	return func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
		return content, state.check(ctx, tx, actor, id)
	}, nil
}
