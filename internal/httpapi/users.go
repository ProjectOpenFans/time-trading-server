package httpapi

import (
	"net/http"
	"net/url"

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
	limit, after, err := parseUserListQuery(c.Request.URL.RawQuery)
	if err != nil {
		writeProfileError(c, err)
		return
	}
	page, err := h.service.List(c.Request.Context(), limit, after)
	if err != nil {
		writeProfileError(c, err)
		return
	}
	var next *string
	if page.Next != nil {
		next = encodeCursor(page.Next.CreatedAt, page.Next.UserID)
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"items": page.Items, "next_cursor": next, "summary": page.Summary})
}

func parseUserListQuery(raw string) (int, *profile.ListCursor, error) {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return 0, nil, profile.ErrInvalidRequest
	}
	limit := 20
	var after *profile.ListCursor
	for key, entries := range values {
		if len(entries) != 1 {
			return 0, nil, profile.ErrInvalidRequest
		}
		switch key {
		case "limit":
			size, ok := parseListLimit(entries[0], profile.MaxListLimit)
			if !ok {
				return 0, nil, profile.ErrInvalidRequest
			}
			limit = size
		case "cursor":
			created, id, ok := decodeCursor(entries[0])
			if !ok {
				return 0, nil, profile.ErrInvalidRequest
			}
			after = &profile.ListCursor{CreatedAt: created, UserID: id}
		default:
			return 0, nil, profile.ErrInvalidRequest
		}
	}
	return limit, after, nil
}
