package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
)

type session struct {
	worker          *Worker
	job             job
	subject         Case
	histories       map[Side][]json.RawMessage
	used            map[Side]int
	said            map[Side]string
	slots           []calendar.Slot
	table, previous *Contract
	turns           []Turn
	refreshFor      Side
}

func (w *Worker) negotiate(ctx context.Context, j job) error {
	c, err := w.loadCase(ctx, j)
	if err != nil {
		return err
	}
	if len(c.Slots) == 0 {
		return w.end(ctx, j, NoSlots, nil)
	}
	if w.runtime == nil {
		return llm.ErrNotConfigured
	}
	j.sellerBrief = booking.SellerBrief{Rate: c.Seller.Rate, Preferences: c.SellerPrivate.Preferences}
	s := session{worker: w, job: j, subject: c, slots: c.Slots, histories: map[Side][]json.RawMessage{}, used: map[Side]int{}, said: map[Side]string{}}
	side := Buyer
	for range 2 * DefaultTurnsPerSide {
		done, err := s.play(ctx, side)
		if done || err != nil {
			return err
		}
		side = side.other()
	}
	return w.end(ctx, j, TurnsExhausted, s.turns)
}

func (s *session) play(ctx context.Context, side Side) (bool, error) {
	number := s.used[side] + 1
	own, theirs := DefaultTurnsPerSide-number, DefaultTurnsPerSide-s.used[side.other()]
	allowed := allowedActions(s.table, side, own, theirs)
	in := turnInput{Side: side, Turn: turnFacts{number, own, theirs, allowed}, CounterpartyMessage: s.said[side.other()], CurrentContract: viewTable(s.table, side)}
	if number == 1 || s.refreshFor == side {
		s.refreshFor = ""
		in.Brief = s.subject.brief(side, s.slots)
	}
	if s.table != nil && s.table.ProposedBy != side {
		changes := describeChanges(s.previous, *s.table)
		in.Changes = &changes
	}
	actor := s.job.buyer
	if side == Seller {
		actor = s.job.seller
	}
	for rejected := 0; rejected <= maxReruns; {
		if err := s.job.active(ctx, s.worker.db, s.worker.now()); err != nil {
			return false, err
		}
		raw, err := json.Marshal(in)
		if err != nil {
			return false, err
		}
		result, err := s.worker.runtime.RunObserved(ctx, "a2a-negotiation", agent.Actor{UserID: actor}, s.histories[side], string(raw), func(o agent.Observation) {
			switch o.Event.Kind {
			case "skill_load", "skill_reload", "skill_reuse":
				log.Printf("a2a request=%d side=%s turn=%d skill=%s event=%s", s.job.id, side, number, o.Event.Name, o.Event.Kind)
			}
		})
		if errors.Is(err, agent.ErrInvalidOutput) || errors.Is(err, agent.ErrOutputTruncated) {
			rejected++
			in.Rejection = "请按契约输出完整的单个JSON对象。省略不适用的字段，不要写null和未声明字段。"
			continue
		}
		if err != nil {
			return false, err
		}
		d, rejection, err := decide(result.Output.JSON, side, allowed, s.table, s.slots)
		if err != nil {
			return false, err
		}
		if rejection != "" {
			rejected++
			in.Rejection = rejection
			continue
		}
		turn := Turn{Side: side, Number: number, Choice: d.choice, Message: d.message, Contract: d.contract, At: s.worker.now().UTC()}
		turns := append(s.turns, turn)
		switch d.choice {
		case Accept:
			slots, err := s.worker.agree(ctx, s.job, *s.table, turns)
			if err != nil {
				return false, err
			}
			if slots == nil {
				return true, nil
			}
			if len(slots) == 0 {
				return true, s.worker.end(ctx, s.job, NoSlots, turns)
			}
			s.slots, s.refreshFor = slots, side.other()
			allowed = slices.DeleteFunc(slices.Clone(allowed), func(a Action) bool { return a == Accept || a == Reply })
			in.Turn.AllowedActions = allowed
			in.Brief = s.subject.brief(side, slots)
			in.Rejection = "桌上合同的时间已不可用。请在更新后的可约时段中重新提案，或结束协商。"
			continue
		case NoDeal:
			return true, s.worker.end(ctx, s.job, Declined, turns)
		}
		s.turns = turns
		s.used[side]++
		s.histories[side] = append(s.histories[side], result.NewMessages...)
		s.said[side] = d.message
		if d.contract != nil {
			s.previous, s.table = s.table, d.contract
		}
		return false, nil
	}
	return false, ErrRejected
}

func publicMessages(turns []Turn) []booking.BrokerMessage {
	messages := make([]booking.BrokerMessage, 0, len(turns))
	var previous *Contract
	for _, t := range turns {
		summary := t.Message
		switch t.Choice {
		case Propose:
			c := t.Contract
			summary = fmt.Sprintf("提议《%s》，%s，%d分钟，时价%d元，总价%d.%02d元。", c.Title, describeSlot(c.Slot), c.DurationMinutes, c.HourlyRateCents/100, c.TotalPriceCents/100, c.TotalPriceCents%100)
			if previous != nil {
				var edits []string
				if c.Details != previous.Details {
					edits = append(edits, "服务内容")
				}
				if c.Title != previous.Title {
					edits = append(edits, "标题")
				}
				if c.LocationMode != previous.LocationMode || c.LocationAddress != previous.LocationAddress {
					edits = append(edits, "会面安排")
				}
				if c.DurationMinutes != previous.DurationMinutes || c.StartAt != previous.StartAt {
					edits = append(edits, "约定时间")
				}
				if c.HourlyRateCents != previous.HourlyRateCents {
					edits = append(edits, "时价")
				}
				if len(edits) > 0 {
					summary += "本轮调整了" + strings.Join(edits, "、") + "。"
				}
			}
			previous = c
		case Accept:
			summary = "接受当前提案，形成第1版合同。"
		case Reply:
			if i := strings.IndexAny(summary, "。！？\n"); i >= 0 {
				summary = strings.TrimSpace(summary[:i]) + "。"
			}
		default:
			continue
		}
		messages = append(messages, booking.BrokerMessage{RoundNo: t.Number, Side: booking.Role(t.Side), At: t.At, Summary: summary, Message: t.Message})
	}
	return messages
}

func feedback(out Outcome, turns []Turn) (string, string) {
	if out == NoSlots {
		return "所选时间内没有双方都可用的连续时段。", "换一个可约时段，再向同一人发出委托。"
	}
	if onlyPriceDiffers(turns) {
		return "双方提出的总价不同，未谈定合同。", "可以调整出价、时长或服务范围，再发一份委托。"
	}
	return "两位经纪人未能谈定一份双方都能接受的合同。", "可以调整服务范围、出价或时间，再发一份委托。"
}

func lastOpposingQuotes(turns []Turn) (*Contract, *Contract) {
	var last *Contract
	for _, turn := range slices.Backward(turns) {
		if turn.Contract == nil {
			continue
		}
		if last == nil {
			last = turn.Contract
			continue
		}
		if last.ProposedBy != turn.Side {
			return last, turn.Contract
		}
	}
	return last, nil
}

func onlyPriceDiffers(turns []Turn) bool {
	latest, previous := lastOpposingQuotes(turns)
	if latest == nil || previous == nil || latest.TotalPriceCents == previous.TotalPriceCents {
		return false
	}
	atPreviousPrice := *latest
	atPreviousPrice.HourlyRateCents = previous.HourlyRateCents
	atPreviousPrice.TotalPriceCents = previous.TotalPriceCents
	return atPreviousPrice.sameTerms(*previous)
}
