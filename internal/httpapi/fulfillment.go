package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/trademanagement"
)

type allocationFields struct {
	Cents json.RawMessage `json:"buyer_refund_cents"`
	BPS   json.RawMessage `json:"buyer_refund_bps"`
}

func (a allocationFields) value() (booking.Allocation, bool) {
	if (a.Cents == nil) == (a.BPS == nil) {
		return booking.Allocation{}, false
	}
	var result booking.Allocation
	input, target := a.Cents, &result.BuyerRefundCents
	if a.BPS != nil {
		input, target = a.BPS, &result.BuyerRefundBPS
	}
	if err := json.Unmarshal(input, target); err != nil || *target == nil {
		return booking.Allocation{}, false
	}
	return result, true
}

func (h bookingHandlers) openDispute(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	var req struct {
		revisionField
		Reason     string           `json:"reason"`
		Allocation allocationFields `json:"allocation"`
	}
	if !decodeJSONBody(c.Request.Body, &req) || req.Revision < 1 {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	allocation, ok := req.Allocation.value()
	if !ok {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	actor := c.MustGet(authenticatedUser).(auth.User).ID
	b, err := h.service.OpenDispute(c.Request.Context(), actor, id, req.Revision, req.Reason, allocation)
	bookingResult(c, b, actor, http.StatusCreated, err)
}

func (h bookingHandlers) counter(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	var req struct {
		revisionField
		Allocation allocationFields `json:"allocation"`
	}
	if !decodeJSONBody(c.Request.Body, &req) || req.Revision < 1 {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	allocation, ok := req.Allocation.value()
	if !ok {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	actor := c.MustGet(authenticatedUser).(auth.User).ID
	b, err := h.service.Counter(c.Request.Context(), actor, id, req.Revision, allocation)
	bookingResult(c, b, actor, http.StatusCreated, err)
}

func (h bookingHandlers) acceptProposal(c *gin.Context) {
	round, ok := parsePositiveID(c.Param("roundNo"))
	if !ok || round > 2 {
		writeBookingError(c, booking.ErrInvalidRequest)
		return
	}
	bookingDecision(func(ctx context.Context, actor, id, revision int64) (booking.Booking, error) {
		return h.service.AcceptProposal(ctx, actor, id, revision, int(round))
	})(c)
}

func rebook(requests *buyrequest.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := bookingID(c)
		if !ok {
			return
		}
		var req struct {
			Key string `json:"client_request_id"`
		}
		if !decodeJSONBody(c.Request.Body, &req) {
			writeBookingError(c, booking.ErrInvalidRequest)
			return
		}
		actor := c.MustGet(authenticatedUser).(auth.User).ID
		draft, created, err := requests.Rebook(c.Request.Context(), actor, id, req.Key)
		switch {
		case errors.Is(err, buyrequest.ErrRebookDraftDeleted):
			writeError(c, http.StatusGone, "rebook_draft_deleted", "之前创建的再约草稿已删除")
		case errors.Is(err, buyrequest.ErrInvalidRequest):
			writeBookingError(c, booking.ErrInvalidRequest)
		case err != nil:
			writeBookingError(c, err)
		default:
			status := http.StatusOK
			if created {
				status = http.StatusCreated
			}
			c.JSON(status, gin.H{"buy_request_id": draft})
		}
	}
}

func updateMatching(trades *trademanagement.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parsePositiveID(c.Param("id"))
		var req struct {
			revisionField
			Stop *bool   `json:"stop_matching"`
			IDs  []int64 `json:"cancel_booking_ids"`
		}
		if !ok || !emptyQuery(c.Request.URL.RawQuery) || !decodeJSONBody(c.Request.Body, &req) || req.Stop == nil {
			tradeResponse(c, nil, trademanagement.ErrInvalid)
			return
		}
		actor := c.MustGet(authenticatedUser).(auth.User).ID
		d, err := trades.UpdateMatching(c.Request.Context(), actor, id, req.Revision, *req.Stop, req.IDs)
		tradeResponse(c, d, err)
	}
}

func cancelRequest(trades *trademanagement.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parsePositiveID(c.Param("id"))
		var req struct {
			revisionField
			IDs []int64 `json:"cancel_booking_ids"`
		}
		if !ok || !emptyQuery(c.Request.URL.RawQuery) || !decodeJSONBody(c.Request.Body, &req) {
			tradeResponse(c, nil, trademanagement.ErrInvalid)
			return
		}
		actor := c.MustGet(authenticatedUser).(auth.User).ID
		d, err := trades.CancelRequest(c.Request.Context(), actor, id, req.Revision, req.IDs)
		tradeResponse(c, d, err)
	}
}

func reissue(trades *trademanagement.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parsePositiveID(c.Param("id"))
		var req struct {
			Key string `json:"client_request_id"`
		}
		if !ok || !emptyQuery(c.Request.URL.RawQuery) || !decodeJSONBody(c.Request.Body, &req) {
			tradeResponse(c, nil, trademanagement.ErrInvalid)
			return
		}
		draft, created, err := trades.Reissue(c.Request.Context(), c.MustGet(authenticatedUser).(auth.User).ID, id, req.Key)
		if errors.Is(err, buyrequest.ErrReissueDraftDeleted) {
			writeError(c, http.StatusGone, "reissue_draft_deleted", "之前创建的委托草稿已删除")
			return
		}
		if errors.Is(err, trademanagement.ErrRevisionConflict) {
			writeError(c, http.StatusConflict, "buy_request_not_reissuable", "当前委托不能另发一份")
			return
		}
		if err != nil {
			tradeResponse(c, nil, err)
			return
		}
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		c.JSON(status, gin.H{"buy_request_id": draft})
	}
}
