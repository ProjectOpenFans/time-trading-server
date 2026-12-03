package negotiation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"time-trading-server/internal/calendar"
)

type session struct {
	negotiator Negotiator
	subject    Case
	limit      int
	slots      []calendar.Slot
	histories  map[Side][]json.RawMessage
	used       map[Side]int
	readReset  map[Side]bool
	said       map[Side]string
	table      *Contract
	previous   *Contract
	turns      []Turn
}

func (n Negotiator) Negotiate(ctx context.Context, subject Case) (Result, error) {
	if len(subject.Slots) == 0 {
		return Result{Outcome: NoSlots}, nil
	}
	result, err := n.attempt(ctx, subject)
	if err == nil || ctx.Err() != nil {
		return result, err
	}
	return n.attempt(ctx, subject)
}

func (n Negotiator) attempt(ctx context.Context, subject Case) (Result, error) {
	s := session{
		negotiator: n,
		subject:    subject,
		limit:      n.TurnsPerSide,
		slots:      slices.Clone(subject.Slots),
		histories:  make(map[Side][]json.RawMessage),
		used:       make(map[Side]int),
		readReset:  make(map[Side]bool),
		said:       make(map[Side]string),
	}
	if s.limit <= 0 {
		s.limit = DefaultTurnsPerSide
	}
	side := Buyer
	for range 2 * s.limit {
		turn, couldPropose, err := s.play(ctx, side)
		if err != nil {
			return Result{}, err
		}
		s.turns = append(s.turns, turn)
		switch turn.Choice {
		case Accept:
			return Result{Outcome: Agreed, Contract: s.table, Turns: s.turns}, nil
		case NoDeal:
			if couldPropose {
				return Result{Outcome: Declined, Turns: s.turns}, nil
			}
			return Result{Outcome: TurnsExhausted, Turns: s.turns}, nil
		}
		side = side.other()
	}
	return Result{Outcome: TurnsExhausted, Turns: s.turns}, nil
}

func (s *session) input(side Side, allowed []Action) turnInput {
	number := s.used[side] + 1
	in := turnInput{
		Side: side,
		Turn: turnFacts{
			Number:                number,
			OwnTurnsLeft:          s.limit - number,
			CounterpartyTurnsLeft: s.limit - s.used[side.other()],
			AllowedActions:        allowed,
		},
		CounterpartyMessage: s.said[side.other()],
		CurrentContract:     viewTable(s.table, side),
	}
	if number == 1 {
		in.Brief = s.subject.brief(side, s.slots)
	}
	if s.table != nil && s.table.ProposedBy != side {
		changes := describeChanges(s.previous, *s.table)
		in.Changes = &changes
	}
	return in
}

func (s *session) run(ctx context.Context, side Side, in turnInput) (BrokerReply, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return BrokerReply{}, err
	}
	if s.negotiator.TurnTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.negotiator.TurnTimeout)
		defer cancel()
	}
	return s.negotiator.Run(ctx, side, slices.Clone(s.histories[side]), string(raw))
}

func (s *session) check(ctx context.Context, side Side, allowed []Action, reply BrokerReply) (decision, string, error) {
	d, rejection, err := decide(reply.Output, side, allowed, s.table, s.slots)
	if err != nil || rejection != "" {
		return d, rejection, err
	}
	if quote := s.quoted(side, d); quote != "" {
		return d, "消息或合同里照搬了客户私下说的原话（「" + quote + "」）。私下的话不引用：用你自己的话说，或者不说。", nil
	}
	switch d.choice {
	case Accept:
		if s.negotiator.Recheck == nil {
			return d, "", nil
		}
		available, slots, err := s.negotiator.Recheck(ctx, s.table.Slot)
		if err != nil {
			return d, "", err
		}
		if !available {
			s.slots = slots
			return d, fmt.Sprintf("桌上合同的时间已经不可用，不能接受。现在可落的时间段：%s。请用propose改提一个落在这些时段里的合同，或者判定谈不成。", describeSlots(slots)), nil
		}
	case NoDeal:
		if slices.Contains(allowed, Propose) && !s.readReset[side] && !slices.Contains(reply.SkillsRead, pathResetSkill) {
			return d, "请先读取" + pathResetSkill + "，再决定是否判定谈不成。", nil
		}
	}
	return d, "", nil
}

func (s *session) play(ctx context.Context, side Side) (Turn, bool, error) {
	number := s.used[side] + 1
	allowed := allowedActions(s.table, side, s.limit-number, s.limit-s.used[side.other()])
	couldPropose := slices.Contains(allowed, Propose)
	in := s.input(side, allowed)
	var rejections []string
	for {
		reply, err := s.run(ctx, side, in)
		var d decision
		var rejection string
		var invalid *OutputError
		switch {
		case errors.As(err, &invalid):
			rejection = "输出不符合格式要求：" + invalid.Detail + "。只输出一个JSON对象，只用契约里声明的字段；不适用的字段整个省略，不要写null、空字符串或空对象。"
		case err != nil:
			return Turn{}, couldPropose, err
		default:
			d, rejection, err = s.check(ctx, side, allowed, reply)
			if err != nil {
				return Turn{}, couldPropose, err
			}
		}
		if rejection == "" {
			return s.commit(side, d, reply, rejections), couldPropose, nil
		}
		rejections = append(rejections, rejection)
		if len(rejections) > maxReruns {
			return Turn{}, couldPropose, fmt.Errorf("%w: %s", ErrRejected, rejection)
		}
		in.Rejection = rejection
	}
}

func (s *session) commit(side Side, d decision, reply BrokerReply, rejections []string) Turn {
	s.histories[side] = append(s.histories[side], reply.NewMessages...)
	s.used[side]++
	if slices.Contains(reply.SkillsRead, pathResetSkill) {
		s.readReset[side] = true
	}
	s.said[side] = d.message
	turn := Turn{
		Side:    side,
		Number:  s.used[side],
		Choice:  d.choice,
		Message: d.message,
		Internal: Internal{
			Assessment:   d.assessment,
			NoDealReason: d.noDealReason,
			SkillsRead:   slices.Clone(reply.SkillsRead),
			Rejections:   rejections,
		},
	}
	if d.contract != nil {
		s.previous = s.table
		s.table = d.contract
		proposed := *d.contract
		turn.Contract = &proposed
	}
	return turn
}
