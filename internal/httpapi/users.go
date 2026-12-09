package httpapi

import (
	"errors"
	"net/http"

	"net/url"
	"strconv"
	"time-trading-server/internal/auth"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/profile"
)

func (h profileHandlers) search(c *gin.Context) {
	params, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil || len(params) != 1 || len(params["query"]) != 1 {
		writeProfileError(c, profile.ErrInvalidRequest)
		return
	}
	items, err := h.service.Search(c.Request.Context(), params.Get("query"))
	if err != nil {
		writeProfileError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h profileHandlers) list(c *gin.Context) {
	query, err := parseUserListQuery(c.Request.URL.RawQuery)
	if err != nil {
		writeProfileError(c, err)
		return
	}
	if token := sessionToken(c); token != "" {
		user, err := h.accounts.Authenticate(c.Request.Context(), token)
		if err != nil && !errors.Is(err, auth.ErrUnauthorized) {
			writeAuthError(c, err)
			return
		}
		if err == nil {
			query.ViewerID = user.ID
		}
	}
	page, err := h.service.List(c.Request.Context(), query)
	if err != nil {
		writeProfileError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, page)
}

func parseUserListQuery(raw string) (profile.ListQuery, error) {
	query := profile.ListQuery{Limit: 20}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return query, profile.ErrInvalidRequest
	}
	for key, entries := range values {
		if len(entries) != 1 || entries[0] == "" {
			return query, profile.ErrInvalidRequest
		}
		value := entries[0]
		switch key {
		case "limit":
			size, ok := parseListLimit(value, profile.MaxListLimit)
			if !ok {
				return query, profile.ErrInvalidRequest
			}
			query.Limit = size
		case "cursor":
			query.Cursor = value
		case "sort":
			query.Sort = profile.ListSort(value)
		case "city":
			query.City = value
		case "gender":
			query.Gender = value
		case "min_hourly_rate_cents", "max_hourly_rate_cents":
			cents, err := strconv.ParseUint(value, 10, 63)
			if err != nil {
				return query, profile.ErrInvalidRequest
			}
			if key == "min_hourly_rate_cents" {
				query.MinHourlyRateCents = int64(cents)
			} else {
				query.MaxHourlyRateCents = new(int64(cents))
			}
		default:
			return query, profile.ErrInvalidRequest
		}
	}
	return query, nil
}
