package httpapi

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
)

const guestDraftCookie = "buy_request_guest"

func guestDraftCookies(req *http.Request) []*http.Cookie {
	var guests []*http.Cookie
	for _, cookie := range req.Cookies() {
		if strings.HasPrefix(cookie.Name, guestDraftCookie+"_") {
			guests = append(guests, cookie)
		}
	}
	return guests
}

type buyRequestHandlers struct {
	service      *buyrequest.Service
	secureCookie bool
}

func identifyBuyRequestOwner(accounts *auth.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		owner := buyrequest.Owner{}
		if cookie, err := c.Request.Cookie(sessionCookie); err == nil {
			user, err := accounts.Authenticate(c.Request.Context(), cookie.Value)
			if err != nil {
				writeAuthError(c, err)
				return
			}
			owner.UserID = user.ID
		}
		guests := c.Request.CookiesNamed(guestDraftCookie)
		guests = append(guests, guestDraftCookies(c.Request)...)
		for _, guest := range guests {
			owner.GuestTokens = append(owner.GuestTokens, guest.Value)
		}
		c.Set("buyRequestOwner", owner)
		c.Next()
	}
}

func requestOwner(c *gin.Context) buyrequest.Owner {
	owner := c.MustGet("buyRequestOwner").(buyrequest.Owner)
	if owner.UserID == 0 {
		owner.GuestTokens = append(owner.GuestTokens, cookieValues(conversationGuestCookies(c.Request))...)
	}
	return owner
}

type buyRequestInput struct {
	buyrequest.Patch
	Windows json.RawMessage `json:"time_windows"`
}

func decodeRequestObject[T any](body io.Reader, allowEmpty bool) (*T, bool) {
	reader := bufio.NewReader(body)
	if _, err := reader.Peek(1); allowEmpty && err == io.EOF {
		return new(T), true
	}
	var input *T
	ok := decodeJSONBody(reader, &input) && input != nil
	return input, ok
}

func decodeBuyRequestPatch(req *http.Request, allowEmpty bool) (buyrequest.Patch, error) {
	input, ok := decodeRequestObject[buyRequestInput](req.Body, allowEmpty)
	if !ok {
		return buyrequest.Patch{}, buyrequest.ErrInvalidRequest
	}
	if input.Windows == nil {
		return input.Patch, nil
	}
	var windows []struct {
		StartAt string `json:"start_at"`
		EndAt   string `json:"end_at"`
	}
	if !decodeJSONBody(bytes.NewReader(input.Windows), &windows) {
		return buyrequest.Patch{}, buyrequest.ErrWindows
	}
	slots := make([]calendar.Slot, 0, len(windows))
	for _, window := range windows {
		start, startOK := calendar.ParseTime(window.StartAt)
		end, endOK := calendar.ParseTime(window.EndAt)
		if !startOK || !endOK {
			return buyrequest.Patch{}, buyrequest.ErrWindows
		}
		slots = append(slots, calendar.Slot{StartAt: start, EndAt: end})
	}
	input.Patch.TimeWindows = buyrequest.Set(slots)
	return input.Patch, nil
}

func (h buyRequestHandlers) create(c *gin.Context) {
	if !emptyQuery(c.Request.URL.RawQuery) {
		writeBuyRequestError(c, buyrequest.ErrInvalidRequest)
		return
	}
	patch, err := decodeBuyRequestPatch(c.Request, true)
	if err != nil {
		writeBuyRequestError(c, err)
		return
	}
	owner := c.MustGet("buyRequestOwner").(buyrequest.Owner)
	r, guest, err := h.service.Create(c.Request.Context(), owner, patch)
	if err != nil {
		writeBuyRequestError(c, err)
		return
	}
	if guest != "" {
		for _, stale := range guestDraftCookies(c.Request) {
			h.setGuestCookie(c, stale.Name, "", -1)
		}
		h.setGuestCookie(c, guestDraftCookie+"_"+rand.Text(), guest, 0)
	}
	c.JSON(http.StatusCreated, gin.H{"buy_request": r})
}

func (h buyRequestHandlers) setGuestCookie(c *gin.Context, name, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{Name: name, Value: value, MaxAge: maxAge, Path: "/api/buy-requests",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: h.secureCookie})
}

func buyRequestID(c *gin.Context) (int64, bool) {
	id, ok := parsePositiveID(c.Param("id"))
	if !ok || !emptyQuery(c.Request.URL.RawQuery) {
		writeBuyRequestError(c, buyrequest.ErrInvalidRequest)
		return 0, false
	}
	return id, true
}

func (h buyRequestHandlers) get(c *gin.Context) {
	id, ok := buyRequestID(c)
	if !ok {
		return
	}
	r, err := h.service.Get(c.Request.Context(), requestOwner(c), id)
	writeBuyRequest(c, r, err)
}

func (h buyRequestHandlers) update(c *gin.Context) {
	id, ok := buyRequestID(c)
	if !ok {
		return
	}
	patch, err := decodeBuyRequestPatch(c.Request, false)
	if err != nil {
		writeBuyRequestError(c, err)
		return
	}
	r, err := h.service.Update(c.Request.Context(), requestOwner(c), id, patch)
	writeBuyRequest(c, r, err)
}

func (h buyRequestHandlers) publish(c *gin.Context) {
	owner := requestOwner(c)
	if owner.UserID == 0 {
		writeAuthError(c, auth.ErrUnauthorized)
		return
	}
	id, ok := buyRequestID(c)
	if !ok {
		return
	}
	if _, ok := decodeRequestObject[struct{}](c.Request.Body, true); !ok {
		writeBuyRequestError(c, buyrequest.ErrInvalidRequest)
		return
	}
	r, err := h.service.Publish(c.Request.Context(), owner, id)
	writeBuyRequest(c, r, err)
}

func (h buyRequestHandlers) delete(c *gin.Context) {
	id, ok := buyRequestID(c)
	if !ok {
		return
	}
	if err := h.service.Delete(c.Request.Context(), requestOwner(c), id); err != nil {
		writeBuyRequestError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func parseBuyRequestList(raw string) (buyrequest.ListFilter, error) {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return buyrequest.ListFilter{}, buyrequest.ErrInvalidRequest
	}
	filter := buyrequest.ListFilter{Limit: 20}
	for key, entries := range values {
		if len(entries) != 1 || entries[0] == "" {
			return filter, buyrequest.ErrInvalidRequest
		}
		switch key {
		case "status":
			filter.Status = entries[0]
		case "limit":
			n, ok := parseListLimit(entries[0], buyrequest.MaxListLimit)
			if !ok {
				return filter, buyrequest.ErrInvalidRequest
			}
			filter.Limit = n
		case "cursor":
			created, id, ok := decodeCursor(entries[0])
			if !ok {
				return filter, buyrequest.ErrInvalidRequest
			}
			filter.After = &buyrequest.ListCursor{CreatedAt: created, ID: id}
		default:
			return filter, buyrequest.ErrInvalidRequest
		}
	}
	return filter, nil
}

func (h buyRequestHandlers) list(c *gin.Context) {
	filter, err := parseBuyRequestList(c.Request.URL.RawQuery)
	if err != nil {
		writeBuyRequestError(c, err)
		return
	}
	page, err := h.service.List(c.Request.Context(), requestOwner(c), filter)
	if err != nil {
		writeBuyRequestError(c, err)
		return
	}
	var next *string
	if page.Next != nil {
		next = encodeCursor(page.Next.CreatedAt, page.Next.ID)
	}
	c.JSON(http.StatusOK, gin.H{"items": page.Items, "next_cursor": next})
}

func writeBuyRequest(c *gin.Context, r buyrequest.BuyRequest, err error) {
	if err != nil {
		writeBuyRequestError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"buy_request": r})
}

var buyRequestFieldMessages = map[buyrequest.FieldError]string{
	buyrequest.ErrDetails:            "请填写委托详情",
	buyrequest.ErrAttachments:        "请选择最多 9 个可用于当前委托的交易附件",
	buyrequest.ErrPricing:            "请核对用于计算的两项价格，金额须精确到分、时长须精确到整分钟；开放单也可仅确认总预算",
	buyrequest.ErrHourlyRate:         "时价须为正整数，单位为分/小时",
	buyrequest.ErrTarget:             "请选择有公开资料的目标用户，发布时须选择其他用户",
	buyrequest.ErrTitle:              "请填写有效的委托标题",
	buyrequest.ErrDuration:           "购买时长须为正整数，单位为分钟",
	buyrequest.ErrExpectedTotalPrice: "预期总价须为正整数，单位为人民币分",
	buyrequest.ErrWindows:            "请检查候选时段，至少一段需要有可安排的连续时间",
	buyrequest.ErrMeetingMode:        "请选择线上或线下",
	buyrequest.ErrLocation:           "线下委托请填写大致地点",
}

func writeBuyRequestError(c *gin.Context, err error) {
	var field buyrequest.FieldError
	switch {
	case errors.As(err, &field):
		writeError(c, http.StatusBadRequest, "buy_request_invalid_"+string(field), buyRequestFieldMessages[field])
	case errors.Is(err, buyrequest.ErrInvalidRequest):
		writeError(c, http.StatusBadRequest, "invalid_request", "买入委托的请求格式不正确")
	case errors.Is(err, buyrequest.ErrNotFound):
		writeError(c, http.StatusNotFound, "buy_request_not_found", "未找到这份买入委托")
	case errors.Is(err, buyrequest.ErrPublished):
		writeError(c, http.StatusConflict, "buy_request_published", "已发布的委托不能修改或删除")
	case errors.Is(err, buyrequest.ErrUnauthorized):
		writeAuthError(c, auth.ErrUnauthorized)
	default:
		log.Printf("buy request failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}
