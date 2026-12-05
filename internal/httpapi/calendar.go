package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/calendar"
)

type calendarHandlers struct {
	service *calendar.Service
}

var calendarTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(\.\d{1,9})?([Zz]|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func parseCalendarTime(value string) (time.Time, bool) {
	if !calendarTimestamp.MatchString(value) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, strings.ToUpper(value))
	if err != nil {
		return time.Time{}, false
	}
	t = t.UTC()
	return t, t.Year() >= 0 && t.Year() <= 9999
}

func parseCalendarWindow(raw string) (calendar.Window, error) {
	values, err := url.ParseQuery(raw)
	if err != nil || len(values) != 2 || len(values["from"]) != 1 || len(values["to"]) != 1 {
		return calendar.Window{}, calendar.ErrInvalidRequest
	}
	from, startOK := parseCalendarTime(values.Get("from"))
	to, endOK := parseCalendarTime(values.Get("to"))
	if !startOK || !endOK {
		return calendar.Window{}, calendar.ErrInvalidRequest
	}
	return calendar.Window{From: from, To: to}, nil
}

func decodeAvailability(body io.Reader) (calendar.AvailabilityInput, error) {
	var input struct {
		StartAt *string         `json:"start_at"`
		EndAt   *string         `json:"end_at"`
		Repeat  json.RawMessage `json:"repeat"`
	}
	if !decodeJSONBody(body, &input) || input.StartAt == nil || input.EndAt == nil {
		return calendar.AvailabilityInput{}, calendar.ErrInvalidRequest
	}
	start, startOK := parseCalendarTime(*input.StartAt)
	end, endOK := parseCalendarTime(*input.EndAt)
	if !startOK || !endOK {
		return calendar.AvailabilityInput{}, calendar.ErrInvalidRequest
	}
	result := calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: end}}
	if input.Repeat != nil {
		if err := json.Unmarshal(input.Repeat, &result.Repeat); err != nil || result.Repeat == "" {
			return calendar.AvailabilityInput{}, calendar.ErrInvalidRequest
		}
	}
	return result, nil
}

func (h calendarHandlers) getOwn(c *gin.Context) {
	window, err := parseCalendarWindow(c.Request.URL.RawQuery)
	if err != nil {
		writeCalendarError(c, err)
		return
	}
	userID := c.MustGet(authenticatedUser).(auth.User).ID
	schedule, err := h.service.OwnerCalendar(c.Request.Context(), userID, window)
	if err != nil {
		writeCalendarError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"calendar": schedule})
}

func (h calendarHandlers) getPublic(c *gin.Context) {
	userID, ok := parsePositiveID(c.Param("userId"))
	if !ok {
		writeCalendarError(c, calendar.ErrInvalidRequest)
		return
	}
	window, err := parseCalendarWindow(c.Request.URL.RawQuery)
	if err != nil {
		writeCalendarError(c, err)
		return
	}
	slots, err := h.service.AvailableSlots(c.Request.Context(), userID, window)
	if err != nil {
		writeCalendarError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"calendar": gin.H{
		"user_id": userID, "from": window.From, "to": window.To,
		"available_slots": slots, "available_minutes": calendar.TotalMinutes(slots),
	}})
}

func (h calendarHandlers) setDateOverride(c *gin.Context) {
	var body struct {
		StartAt string             `json:"start_at"`
		EndAt   string             `json:"end_at"`
		State   calendar.DateState `json:"state"`
	}
	if !decodeJSONBody(c.Request.Body, &body) {
		writeCalendarError(c, calendar.ErrInvalidRequest)
		return
	}
	start, startOK := parseCalendarTime(body.StartAt)
	end, endOK := parseCalendarTime(body.EndAt)
	if !startOK || !endOK {
		writeCalendarError(c, calendar.ErrInvalidRequest)
		return
	}
	change := calendar.DateOverride{Slot: calendar.Slot{StartAt: start, EndAt: end}, State: body.State}
	userID := c.MustGet(authenticatedUser).(auth.User).ID
	if err := h.service.SetDateOverride(c.Request.Context(), userID, change); err != nil {
		writeCalendarError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h calendarHandlers) create(c *gin.Context) {
	input, err := decodeAvailability(c.Request.Body)
	if err != nil {
		writeCalendarError(c, err)
		return
	}
	userID := c.MustGet(authenticatedUser).(auth.User).ID
	record, err := h.service.Create(c.Request.Context(), userID, input)
	if err != nil {
		writeCalendarError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"availability": record})
}

func (h calendarHandlers) update(c *gin.Context) {
	id, ok := parsePositiveID(c.Param("availabilityId"))
	if !ok {
		writeCalendarError(c, calendar.ErrInvalidRequest)
		return
	}
	input, err := decodeAvailability(c.Request.Body)
	if err != nil {
		writeCalendarError(c, err)
		return
	}
	userID := c.MustGet(authenticatedUser).(auth.User).ID
	record, err := h.service.Update(c.Request.Context(), userID, id, input)
	if err != nil {
		writeCalendarError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"availability": record})
}

func (h calendarHandlers) delete(c *gin.Context) {
	id, ok := parsePositiveID(c.Param("availabilityId"))
	if !ok {
		writeCalendarError(c, calendar.ErrInvalidRequest)
		return
	}
	userID := c.MustGet(authenticatedUser).(auth.User).ID
	if err := h.service.Delete(c.Request.Context(), userID, id); err != nil {
		writeCalendarError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func writeCalendarError(c *gin.Context, err error) {
	var bound *calendar.BoundBookingsError
	switch {
	case errors.As(err, &bound):
		writeBoundBookings(c, bound)
	case errors.Is(err, calendar.ErrInvalidRequest):
		writeError(c, http.StatusBadRequest, "invalid_request", "时段或请求格式不正确")
	case errors.Is(err, calendar.ErrAvailabilityNotFound):
		writeError(c, http.StatusNotFound, "availability_not_found", "开放时段不存在")
	case errors.Is(err, calendar.ErrAvailabilityConflict):
		writeError(c, http.StatusConflict, "availability_conflict", "与已有开放时段重叠")
	default:
		log.Printf("calendar request failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}

func writeBoundBookings(c *gin.Context, err *calendar.BoundBookingsError) {
	c.AbortWithStatusJSON(http.StatusConflict, gin.H{
		"code": "calendar_slot_bound", "message": "该时段有进行中的谈判，请先改约或结束相关谈判",
		"bookings": err.Bookings,
	})
}
