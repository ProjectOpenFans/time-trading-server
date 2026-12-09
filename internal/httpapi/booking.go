package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
)

type bookingHandlers struct {
	service *booking.Service
}

func emptyQuery(raw string) bool {
	values, err := url.ParseQuery(raw)
	return err == nil && len(values) == 0
}

func (h bookingHandlers) transcript(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	messages, err := h.service.Transcript(c.Request.Context(), c.MustGet(authenticatedUser).(auth.User).ID, id)
	if err != nil {
		writeBookingError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"messages": messages})
}

func parseBookingList(raw string) (booking.ListFilter, error) {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return booking.ListFilter{}, booking.ErrInvalidRequest
	}
	filter := booking.ListFilter{Limit: 20}
	for key, entries := range values {
		if len(entries) != 1 || entries[0] == "" {
			return filter, booking.ErrInvalidRequest
		}
		value := entries[0]
		switch key {
		case "role":
			filter.Role = value
		case "status":
			filter.Status = booking.Status(value)
		case "limit":
			limit, ok := parseListLimit(value, booking.MaxListLimit)
			if !ok {
				return filter, booking.ErrInvalidRequest
			}
			filter.Limit = limit
		case "cursor":
			created, id, ok := decodeCursor(value)
			if !ok {
				return filter, booking.ErrInvalidRequest
			}
			filter.After = &booking.ListCursor{CreatedAt: created, ID: id}
		default:
			return filter, booking.ErrInvalidRequest
		}
	}
	return filter, nil
}

func (h bookingHandlers) list(c *gin.Context) {
	filter, err := parseBookingList(c.Request.URL.RawQuery)
	if err != nil {
		writeBookingError(c, err)
		return
	}
	actor := c.MustGet(authenticatedUser).(auth.User)
	page, err := h.service.List(c.Request.Context(), actor.ID, filter)
	if err != nil {
		writeBookingError(c, err)
		return
	}
	var next *string
	if page.Next != nil {
		next = encodeCursor(page.Next.CreatedAt, page.Next.ID)
	}
	c.JSON(http.StatusOK, gin.H{"items": page.Items, "next_cursor": next})
}

func bookingID(c *gin.Context) (int64, bool) {
	id, ok := parsePositiveID(c.Param("bookingId"))
	if !ok || !emptyQuery(c.Request.URL.RawQuery) {
		writeBookingError(c, booking.ErrInvalidRequest)
		return 0, false
	}
	return id, true
}

func (h bookingHandlers) get(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	actor := c.MustGet(authenticatedUser).(auth.User)
	b, err := h.service.Get(c.Request.Context(), actor.ID, id)
	if err != nil {
		writeBookingError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"booking": b.Detail(actor.ID)})
}

func writeBookingError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, booking.ErrInvalidRequest):
		writeError(c, http.StatusBadRequest, "invalid_request", "预约请求格式或内容不正确")
	case errors.Is(err, booking.ErrForbidden):
		writeError(c, http.StatusForbidden, "forbidden", "无权执行该预约操作")
	case errors.Is(err, booking.ErrNotFound):
		writeError(c, http.StatusNotFound, "booking_not_found", "预约不存在")
	case errors.Is(err, booking.ErrVersionConflict):
		writeError(c, http.StatusConflict, "booking_version_conflict", "交易已更新，请刷新详情后重试")
	case errors.Is(err, booking.ErrOfferLimitReached):
		writeError(c, http.StatusConflict, "offer_limit_reached", "你的三次出价机会已用完")
	case errors.Is(err, booking.ErrSourceClosed):
		writeError(c, http.StatusConflict, "matching_closed", "委托已停止匹配")
	case errors.Is(err, booking.ErrSourceFull):
		writeError(c, http.StatusConflict, "buy_request_booking_limit", "委托的交易名额已满")
	case errors.Is(err, booking.ErrOfferUnchanged):
		writeError(c, http.StatusConflict, "offer_unchanged", "报价与当前条款相同")
	case errors.Is(err, booking.ErrDraftConflict):
		writeError(c, http.StatusConflict, "booking_draft_conflict", "私有草稿已更新，请核对最新草稿")
	case errors.Is(err, booking.ErrSlotUnavailable):
		writeError(c, http.StatusConflict, "slot_unavailable", "该时段不可预约")
	case errors.Is(err, booking.ErrSellerCalendarConflict):
		writeError(c, http.StatusConflict, "seller_calendar_conflict", "卖方日程冲突")
	case errors.Is(err, booking.ErrBuyerCalendarConflict):
		writeError(c, http.StatusConflict, "buyer_calendar_conflict", "买方日程冲突")
	case errors.Is(err, booking.ErrInvalidBookingState):
		writeError(c, http.StatusConflict, "invalid_booking_state", "当前预约状态不允许该操作")
	case errors.Is(err, booking.ErrCancelDeadlinePassed):
		writeError(c, http.StatusConflict, "cancel_deadline_passed", "已超过取消时限")
	default:
		log.Printf("booking request failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}

type revisionField struct {
	Revision int64 `json:"expected_revision"`
}

type versionFields struct {
	Title             string          `json:"title"`
	Details           string          `json:"details"`
	StartAt           string          `json:"start_at"`
	EndAt             string          `json:"end_at"`
	Rate              int64           `json:"hourly_rate_cents"`
	MeetingMode       string          `json:"meeting_mode"`
	Location          json.RawMessage `json:"location"`
	AttachmentFileIDs []string        `json:"attachment_file_ids"`
}

func (h bookingHandlers) propose(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	var req struct {
		revisionField
		Base  int           `json:"base_version_no"`
		Terms versionFields `json:"terms"`
	}
	if !decodeJSONBody(c.Request.Body, &req) || req.Revision < 1 || req.Base < 1 {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	f := req.Terms
	start, startOK := calendar.ParseTime(f.StartAt)
	end, endOK := calendar.ParseTime(f.EndAt)
	var location *string
	if !startOK || !endOK || json.Unmarshal(f.Location, &location) != nil {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	terms := booking.VersionInput{Slot: calendar.Slot{StartAt: start, EndAt: end}, Title: f.Title, Details: f.Details, HourlyRateCents: f.Rate, MeetingMode: f.MeetingMode, Location: location, AttachmentFileIDs: f.AttachmentFileIDs}
	actor := c.MustGet(authenticatedUser).(auth.User)
	b, err := h.service.Propose(c.Request.Context(), actor.ID, id, req.Revision, req.Base, terms)
	bookingResult(c, b, actor.ID, http.StatusCreated, err)
}

func bookingResult(c *gin.Context, b booking.Booking, actor int64, status int, err error) {
	if err != nil {
		writeBookingError(c, err)
		return
	}
	c.JSON(status, gin.H{"booking": b.Detail(actor)})
}

func bookingDecision(run func(context.Context, int64, int64, int64) (booking.Booking, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := bookingID(c)
		if !ok {
			return
		}
		var req revisionField
		if !decodeJSONBody(c.Request.Body, &req) || req.Revision < 1 {
			writeBookingError(c, booking.ErrInvalidRequest)
			return
		}
		actor := c.MustGet(authenticatedUser).(auth.User)
		b, err := run(c.Request.Context(), actor.ID, id, req.Revision)
		bookingResult(c, b, actor.ID, http.StatusOK, err)
	}
}

func (h bookingHandlers) sign(c *gin.Context) {
	version, ok := parsePositiveID(c.Param("versionNo"))
	if !ok {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	bookingDecision(func(ctx context.Context, actor, id, revision int64) (booking.Booking, error) {
		return h.service.Sign(ctx, actor, id, revision, int(version))
	})(c)
}

func (h bookingHandlers) roomDraft(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	draft, err := h.service.RoomDraft(c.Request.Context(), c.MustGet(authenticatedUser).(auth.User).ID, id)
	if err != nil {
		writeBookingError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"draft": draft})
}

func (h bookingHandlers) editRoomDraft(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	var edit booking.DraftEdit
	if !decodeJSONBody(c.Request.Body, &edit) {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	draft, err := h.service.EditRoomDraft(c.Request.Context(), c.MustGet(authenticatedUser).(auth.User).ID, id, edit)
	if err != nil {
		writeBookingError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"draft": draft})
}

func (h bookingHandlers) publishRoomDraft(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	var req struct {
		revisionField
		DraftRevision *int64 `json:"expected_draft_revision"`
	}
	if !decodeJSONBody(c.Request.Body, &req) || req.DraftRevision == nil || *req.DraftRevision < 0 || req.Revision < 1 {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	actor := c.MustGet(authenticatedUser).(auth.User).ID
	b, err := h.service.PublishRoomDraft(c.Request.Context(), actor, id, req.Revision, *req.DraftRevision)
	bookingResult(c, b, actor, http.StatusCreated, err)
}
