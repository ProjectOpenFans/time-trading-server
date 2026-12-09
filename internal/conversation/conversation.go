package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/statechange"
)

var (
	ErrInvalid         = errors.New("invalid conversation request")
	ErrNotFound        = errors.New("conversation not found")
	ErrReadOnly        = errors.New("conversation is read only")
	ErrMessageConflict = errors.New("client message ID already used for different input")
)

const DefaultLimit = 20
const MaxLimit = 50

type Service struct {
	db            *sql.DB
	roomAgent     *agent.Runtime
	now           func() time.Time
	bookings      *booking.Service
	requests      *buyrequest.Service
	explainAction func(context.Context, Actor, string) (agent.EditorActionReplyOutput, error)
	PrepareReply  func(ctx context.Context, scene string, actor Actor, conversationID int64, message Message) (ApplyReply, error)
}

func NewService(db *sql.DB) *Service {
	calendars := calendar.NewService(db)
	return &Service{db: db, now: time.Now, bookings: booking.NewService(db, calendars), requests: buyrequest.NewService(db, calendars)}
}

type Actor struct {
	UserID      int64
	GuestTokens []string
}

func (a Actor) guestHashes() string {
	if a.UserID != 0 {
		return "[]"
	}
	return auth.GuestHashesJSON(a.GuestTokens)
}

type Participant struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	UserID    int64  `json:"user_id,omitempty"`
	guestHash string
}

type Card struct {
	Type    string          `json:"type"`
	Data    json.RawMessage `json:"data"`
	Version string          `json:"version,omitempty"`
}

type Message struct {
	editorVersion       string
	draft               *DraftContext
	ID                  int64     `json:"id"`
	SenderParticipantID int64     `json:"sender_participant_id"`
	ClientMessageID     string    `json:"client_message_id,omitempty"`
	ClientActionID      string    `json:"client_action_id,omitempty"`
	Text                string    `json:"text"`
	Cards               []Card    `json:"cards"`
	ReplyToID           *int64    `json:"reply_to_id,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

type BookingRoom struct {
	BookingID       int64      `json:"booking_id"`
	BookingRevision int64      `json:"booking_revision"`
	BookingStatus   string     `json:"booking_status"`
	ChatClosesAt    *time.Time `json:"chat_closes_at"`
}
type RoomState struct {
	*BookingRoom
	ReadOnly bool `json:"read_only"`
}
type Summary struct {
	RoomState
	UnreadCount        *int64    `json:"unread_count,omitempty"`
	ID                 int64     `json:"id"`
	Scene              string    `json:"scene"`
	Title              string    `json:"title"`
	TargetAvatar       string    `json:"target_avatar,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	LastActivityAt     time.Time `json:"last_activity_at"`
	LastMessagePreview string    `json:"last_message_preview"`
}

type MessagePage struct {
	Room    *RoomState `json:"room,omitempty"`
	Items   []Message  `json:"items"`
	HasMore bool       `json:"has_more"`
}

type ReadPosition struct {
	SelfLastReadMessageID *int64 `json:"self_last_read_message_id"`
}

type Detail struct {
	*ReadPosition
	Conversation      Summary       `json:"conversation"`
	Participants      []Participant `json:"participants"`
	SelfParticipantID int64         `json:"self_participant_id"`
	PinnedCards       []Card        `json:"pinned_cards"`
	Messages          MessagePage   `json:"messages"`
}

type DraftContext struct {
	BaseVersionNo int                  `json:"base_version_no"`
	Changes       booking.DraftChanges `json:"changes"`
}

type SendInput struct {
	FileIDs         []string      `json:"file_ids,omitempty"`
	DraftContext    *DraftContext `json:"draft_context,omitempty"`
	ClientMessageID string        `json:"client_message_id"`
	Text            string        `json:"text"`
}

type SendResult struct {
	Feedback    string   `json:"feedback,omitempty"`
	Message     Message  `json:"message"`
	Reply       *Message `json:"reply"`
	PinnedCards []Card   `json:"pinned_cards"`
}

type ReplyContent struct {
	awaiting    string
	outcome     *actionOutcome
	Text        string
	Cards       []Card
	StateUpdate *statechange.Update
}

type ApplyReply func(ctx context.Context, tx *sql.Tx) (ReplyContent, error)
