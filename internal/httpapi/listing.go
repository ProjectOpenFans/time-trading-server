package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
)

type listingHandlers struct {
	service *profile.Service
}

func requireListing(profiles *profile.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		user := c.MustGet(authenticatedUser).(auth.User)
		if err := profiles.RequireListing(c.Request.Context(), user.ID); err != nil {
			writeListingError(c, err)
			return
		}
		c.Next()
	}
}

func (h listingHandlers) create(c *gin.Context) {
	input, ok := decodeRequestObject[struct {
		profile.ListingInput
		Slots []json.RawMessage `json:"availabilities"`
	}](c.Request.Body, false)
	if !ok || !emptyQuery(c.Request.URL.RawQuery) {
		writeListingError(c, profile.ErrInvalidRequest)
		return
	}
	input.Availabilities = make([]calendar.AvailabilityInput, 0, len(input.Slots))
	for _, raw := range input.Slots {
		slot, err := decodeAvailability(bytes.NewReader(raw))
		if err != nil {
			writeListingError(c, profile.ErrListingAvailability)
			return
		}
		input.Availabilities = append(input.Availabilities, slot)
	}
	user := c.MustGet(authenticatedUser).(auth.User)
	listing, err := h.service.CreateListing(c.Request.Context(), user.ID, input.ListingInput)
	writeListing(c, http.StatusCreated, listing, err)
}

func (h listingHandlers) get(c *gin.Context) {
	if !emptyQuery(c.Request.URL.RawQuery) {
		writeListingError(c, profile.ErrInvalidRequest)
		return
	}
	user := c.MustGet(authenticatedUser).(auth.User)
	listing, err := h.service.GetListing(c.Request.Context(), user.ID)
	if errors.Is(err, profile.ErrListingRequired) {
		writeError(c, http.StatusNotFound, "listing_not_found", "还未完成首次上架")
		return
	}
	writeListing(c, http.StatusOK, listing, err)
}

type clearableListingField[T any] struct{ value *T }

func (f *clearableListingField[T]) UnmarshalJSON(raw []byte) error {
	f.value = new(T)
	return json.Unmarshal(raw, f.value)
}

func (h listingHandlers) update(c *gin.Context) {
	input, ok := decodeRequestObject[struct {
		Tags        json.RawMessage                 `json:"tags"`
		Rate        json.RawMessage                 `json:"expected_hourly_rate_cents"`
		Bio         clearableListingField[string]   `json:"bio"`
		Attachments clearableListingField[[]string] `json:"attachment_file_ids"`
		Preferences clearableListingField[[]string] `json:"trading_preferences"`
	}](c.Request.Body, false)
	if !ok || !emptyQuery(c.Request.URL.RawQuery) {
		writeListingError(c, profile.ErrInvalidRequest)
		return
	}
	patch := profile.ListingPatch{Bio: input.Bio.value, AttachmentFileIDs: input.Attachments.value, TradingPreferences: input.Preferences.value}
	if input.Tags != nil {
		if err := json.Unmarshal(input.Tags, &patch.Tags); err != nil || patch.Tags == nil {
			writeListingError(c, profile.ErrListingTags)
			return
		}
	}
	if input.Rate != nil {
		if err := json.Unmarshal(input.Rate, &patch.ExpectedHourlyRateCents); err != nil || patch.ExpectedHourlyRateCents == nil {
			writeListingError(c, profile.ErrListingRate)
			return
		}
	}
	user := c.MustGet(authenticatedUser).(auth.User)
	listing, err := h.service.UpdateListing(c.Request.Context(), user.ID, patch)
	writeListing(c, http.StatusOK, listing, err)
}

func writeListing(c *gin.Context, status int, listing profile.Listing, err error) {
	if err != nil {
		writeListingError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(status, gin.H{"listing": listing})
}

var listingFieldMessages = map[profile.ListingFieldError]string{
	profile.ErrListingTags:         "请填写 1 至 20 个不同的公开标签，每个最多 20 字",
	profile.ErrListingRate:         "公开时价须为每小时正整数元，请用分填写",
	profile.ErrListingAvailability: "请填写有效的可交易时段，首次上架至少需要一段未来可交易时间",
	profile.ErrListingBio:          "简介须为单行且最多 20 字",
	profile.ErrListingAttachments:  "请选择最多 10 个本人已上传的作品文件",
	profile.ErrListingPreferences:  "请填写有效的交易倾向条目",
}

func writeListingError(c *gin.Context, err error) {
	var field profile.ListingFieldError
	switch {
	case errors.As(err, &field):
		writeError(c, http.StatusBadRequest, "invalid_listing_"+string(field), listingFieldMessages[field])
	case errors.Is(err, profile.ErrInvalidRequest):
		writeError(c, http.StatusBadRequest, "invalid_request", "上架请求格式不正确")
	case errors.Is(err, profile.ErrListingRequired):
		writeError(c, http.StatusConflict, "listing_required", "请先完成首次上架")
	case errors.Is(err, profile.ErrAlreadyListed):
		writeError(c, http.StatusConflict, "already_listed", "已完成首次上架")
	case errors.Is(err, calendar.ErrAvailabilityConflict):
		writeCalendarError(c, err)
	default:
		log.Printf("listing request failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}
