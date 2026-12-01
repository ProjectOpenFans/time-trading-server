package httpapi

import (
	"crypto/rand"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation"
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
		filter.AfterID, ok = parsePositiveID(values.Get("after_id"))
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

func writeConversationError(c *gin.Context, err error) {
	var field buyrequest.FieldError
	switch {
	case errors.As(err, &field):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": "buy_request_invalid_" + string(field), "message": buyRequestFieldMessages[field], "field": string(field)})
	case errors.Is(err, buyrequest.ErrUnauthorized), errors.Is(err, auth.ErrUnauthorized):
		writeAuthError(c, auth.ErrUnauthorized)
	case errors.Is(err, buyrequest.ErrPublished), errors.Is(err, buyrequest.ErrNotFound):
		writeBuyRequestError(c, err)
	case errors.Is(err, conversation.ErrActionConflict):
		writeError(c, http.StatusConflict, "action_id_conflict", "该操作 ID 已用于其他操作")
	case errors.Is(err, conversation.ErrInvalid):
		writeError(c, http.StatusBadRequest, "invalid_request", "会话请求的场景、消息或分页参数无效")
	case errors.Is(err, conversation.ErrNotFound):
		writeError(c, http.StatusNotFound, "conversation_not_found", "未找到这段会话")
	case errors.Is(err, conversation.ErrMessageConflict):
		writeError(c, http.StatusConflict, "message_id_conflict", "该消息 ID 已用于其他正文")
	default:
		log.Printf("conversation failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}
