package httpapi

import (
	"crypto/rand"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sellerprofile"
)

const conversationGuestPrefix = "conversation_guest_"

func conversationGuestCookies(req *http.Request) []*http.Cookie {
	var guests []*http.Cookie
	for _, cookie := range req.Cookies() {
		if strings.HasPrefix(cookie.Name, conversationGuestPrefix) {
			guests = append(guests, cookie)
		}
	}
	return guests
}

func cookieValues(cookies []*http.Cookie) []string {
	values := make([]string, 0, len(cookies))
	for _, cookie := range cookies {
		values = append(values, cookie.Value)
	}
	return values
}

func setConversationCookie(c *gin.Context, name, value string, maxAge int, secure bool) {
	http.SetCookie(c.Writer, &http.Cookie{Name: name, Value: value, MaxAge: maxAge, Path: "/api",
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
}

func identifyConversationActor(accounts *auth.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		actor := conversation.Actor{}
		if cookie, err := c.Request.Cookie(sessionCookie); err == nil {
			user, err := accounts.Authenticate(c.Request.Context(), cookie.Value)
			if err != nil {
				writeAuthError(c, err)
				return
			}
			actor.UserID = user.ID
		} else {
			actor.GuestTokens = cookieValues(conversationGuestCookies(c.Request))
		}
		c.Set("conversationActor", actor)
		c.Next()
	}
}

func conversationActor(c *gin.Context) conversation.Actor {
	return c.MustGet("conversationActor").(conversation.Actor)
}

type conversationHandlers struct {
	service      *conversation.Service
	secureCookie bool
}

func (h conversationHandlers) create(c *gin.Context) {
	input, ok := decodeRequestObject[struct {
		Scene string `json:"scene"`
	}](c.Request.Body, false)
	if !ok || !emptyQuery(c.Request.URL.RawQuery) {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	d, issued, err := h.service.Create(c.Request.Context(), conversationActor(c), input.Scene)
	if err != nil {
		writeConversationError(c, err)
		return
	}
	if issued != "" {
		for _, cookie := range conversationGuestCookies(c.Request) {
			setConversationCookie(c, cookie.Name, "", -1, h.secureCookie)
		}
		setConversationCookie(c, conversationGuestPrefix+rand.Text(), issued, int(auth.SessionLifetime.Seconds()), h.secureCookie)
	}
	c.JSON(http.StatusCreated, d)
}

func (h conversationHandlers) get(c *gin.Context) {
	id, ok := parsePositiveID(c.Param("id"))
	if !ok || !emptyQuery(c.Request.URL.RawQuery) {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	d, err := h.service.Get(c.Request.Context(), conversationActor(c), id)
	if err != nil {
		writeConversationError(c, err)
		return
	}
	c.JSON(http.StatusOK, d)
}

func (h conversationHandlers) delete(c *gin.Context) {
	id, ok := parsePositiveID(c.Param("id"))
	if !ok || !emptyQuery(c.Request.URL.RawQuery) {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	if err := h.service.Delete(c.Request.Context(), conversationActor(c), id); err != nil {
		writeConversationError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h conversationHandlers) send(c *gin.Context) {
	id, ok := parsePositiveID(c.Param("id"))
	if !ok || !emptyQuery(c.Request.URL.RawQuery) {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	input, ok := decodeRequestObject[conversation.SendInput](c.Request.Body, false)
	if !ok {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	result, err := h.service.Send(c.Request.Context(), conversationActor(c), id, *input)
	if err != nil {
		writeConversationError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (h conversationHandlers) act(c *gin.Context) {
	id, valid := parsePositiveID(c.Param("id"))
	in, ok := decodeRequestObject[conversation.ActionInput](c.Request.Body, false)
	if !valid || !ok || !emptyQuery(c.Request.URL.RawQuery) {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	result, err := h.service.Act(c.Request.Context(), conversationActor(c), id, *in)
	if err != nil {
		if result.Reply != nil {
			c.Header("X-Conversation-Reply-Id", strconv.FormatInt(result.Reply.ID, 10))
		}
		writeConversationError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (h conversationHandlers) retry(c *gin.Context) {
	id, valid := parsePositiveID(c.Param("id"))
	messageID, ok := parsePositiveID(c.Param("messageId"))
	_, empty := decodeRequestObject[struct{}](c.Request.Body, true)
	if !valid || !ok || !empty || !emptyQuery(c.Request.URL.RawQuery) {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	result, err := h.service.Retry(c.Request.Context(), conversationActor(c), id, messageID)
	if err != nil {
		writeConversationError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func conversationQuery(raw string, allowed ...string) (url.Values, int, bool) {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return nil, 0, false
	}
	limit := conversation.DefaultLimit
	for key, entries := range values {
		if len(entries) != 1 || entries[0] == "" {
			return nil, 0, false
		}
		if key == "limit" {
			var ok bool
			limit, ok = parseListLimit(entries[0], conversation.MaxLimit)
			if !ok {
				return nil, 0, false
			}
		} else if !slices.Contains(allowed, key) {
			return nil, 0, false
		}
	}
	return values, limit, true
}

func (h conversationHandlers) list(c *gin.Context) {
	values, limit, ok := conversationQuery(c.Request.URL.RawQuery, "cursor", "scene")
	if !ok {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	filter := conversation.ListFilter{Limit: limit, Scene: values.Get("scene")}
	if cursor := values.Get("cursor"); cursor != "" {
		activity, id, ok := decodeCursor(cursor)
		if !ok {
			writeConversationError(c, conversation.ErrInvalid)
			return
		}
		filter.After = &conversation.Cursor{Activity: activity, ID: id}
	}
	page, err := h.service.List(c.Request.Context(), conversationActor(c), filter)
	if err != nil {
		writeConversationError(c, err)
		return
	}
	var next *string
	if page.Next != nil {
		next = encodeCursor(page.Next.Activity, page.Next.ID)
	}
	c.JSON(http.StatusOK, gin.H{"items": page.Items, "next_cursor": next})
}

func (h conversationHandlers) history(c *gin.Context) {
	id, ok := parsePositiveID(c.Param("id"))
	values, limit, valid := conversationQuery(c.Request.URL.RawQuery, "before_id", "after_id")
	if !ok || !valid || values.Has("before_id") && values.Has("after_id") {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	filter := conversation.MessageFilter{Limit: limit}
	if values.Has("before_id") {
		filter.BeforeID, ok = parsePositiveID(values.Get("before_id"))
	} else if values.Has("after_id") {
		var after int64
		if values.Get("after_id") != "0" {
			after, ok = parsePositiveID(values.Get("after_id"))
		}
		filter.AfterID = &after
	}
	if !ok {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	page, err := h.service.Messages(c.Request.Context(), conversationActor(c), id, filter)
	if err != nil {
		writeConversationError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

func (h conversationHandlers) markRead(c *gin.Context) {
	id, ok := parsePositiveID(c.Param("id"))
	in, valid := decodeRequestObject[struct {
		ID int64 `json:"last_read_message_id"`
	}](c.Request.Body, false)
	if !ok || !valid || !emptyQuery(c.Request.URL.RawQuery) {
		writeConversationError(c, conversation.ErrInvalid)
		return
	}
	last, err := h.service.MarkRead(c.Request.Context(), conversationActor(c), id, in.ID)
	if err != nil {
		writeConversationError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"last_read_message_id": last})
}

func writeConversationError(c *gin.Context, err error) {
	var field buyrequest.FieldError
	var listingField profile.ListingFieldError
	var bound *calendar.BoundBookingsError
	switch {
	case errors.Is(err, booking.ErrInvalidBookingState), errors.Is(err, booking.ErrVersionConflict), errors.Is(err, booking.ErrInvalidRequest):
		writeBookingError(c, err)
	case errors.As(err, &bound):
		writeBoundBookings(c, bound)
	case errors.Is(err, files.ErrInvalid):
		writeError(c, http.StatusBadRequest, "invalid_file", "请选择已上传且用途匹配的本人文件")
	case errors.Is(err, profile.ErrInvalidRequest):
		writeProfileError(c, err)
	case errors.As(err, &listingField):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": "invalid_listing_" + string(listingField), "message": listingFieldMessages[listingField], "field": string(listingField)})
	case errors.Is(err, profile.ErrNotFound):
		writeProfileError(c, err)
	case errors.Is(err, profile.ErrListingRequired):
		writeListingError(c, err)
	case errors.Is(err, sellerprofile.ErrNotOwner):
		writeError(c, http.StatusNotFound, "conversation_not_found", "未找到这段会话")
	case errors.Is(err, sellerprofile.ErrTags), errors.Is(err, sellerprofile.ErrPreference):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": "invalid_public_tags", "message": "请填写 1 至 20 个有效的公开标签；接单偏好不能作为公开标签", "field": "tag_changes"})
	case errors.Is(err, sellerprofile.ErrWeeklyScope):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": "weekly_scope_required", "message": "整组修改请指定 series，指定日期的调整请填写 date_overrides", "field": "availability_changes"})
	case errors.Is(err, calendar.ErrAvailabilityConflict):
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"code": "availability_conflict", "message": "开放时段重叠，请调整后再保存", "field": "availability_changes"})
	case errors.Is(err, calendar.ErrInvalidDateOverride):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": "invalid_request", "message": "请核对日期区间和开放状态", "field": "date_overrides"})
	case errors.Is(err, calendar.ErrInvalidRequest):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": "invalid_request", "message": "请核对时段、重复方式和修改范围", "field": "availability_changes"})
	case errors.Is(err, calendar.ErrAvailabilityNotFound):
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"code": "availability_not_found", "message": "找不到本人的开放时段", "field": "availability_changes"})
	case errors.As(err, &field):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": "buy_request_invalid_" + string(field), "message": buyRequestFieldMessages[field], "field": string(field)})
	case errors.Is(err, buyrequest.ErrUnauthorized), errors.Is(err, auth.ErrUnauthorized):
		writeAuthError(c, auth.ErrUnauthorized)
	case errors.Is(err, buyrequest.ErrPublished), errors.Is(err, buyrequest.ErrNotFound):
		writeBuyRequestError(c, err)
	case errors.Is(err, conversation.ErrActionConflict):
		writeError(c, http.StatusConflict, "action_id_conflict", "该操作 ID 已用于其他操作")
	case errors.Is(err, booking.ErrDraftConflict), errors.Is(err, booking.ErrSlotUnavailable), errors.Is(err, booking.ErrBuyerCalendarConflict), errors.Is(err, booking.ErrSellerCalendarConflict):
		writeBookingError(c, err)
	case errors.Is(err, conversation.ErrReadOnly):
		writeError(c, http.StatusConflict, "conversation_read_only", "这段会话已转为只读")
	case errors.Is(err, conversation.ErrEditorVersion):
		writeError(c, http.StatusConflict, "editor_version_conflict", "面板内容已更新，请重新打开会话面板，核对后再提交")
	case errors.Is(err, conversation.ErrRetrySuperseded):
		writeError(c, http.StatusConflict, "message_retry_superseded", "这条消息之后已有新进展，请根据当前面板发送新消息")
	case errors.Is(err, conversation.ErrInvalid):
		writeError(c, http.StatusBadRequest, "invalid_request", "会话请求的场景、消息或分页参数无效")
	case errors.Is(err, conversation.ErrNotFound):
		writeError(c, http.StatusNotFound, "conversation_not_found", "未找到这段会话")
	case errors.Is(err, conversation.ErrMessageConflict):
		writeError(c, http.StatusConflict, "message_id_conflict", "该消息 ID 已用于不同的正文或草稿")
	default:
		log.Printf("conversation failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}
