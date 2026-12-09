package httpapi

import (
	"errors"
	"log"
	"net/http"
	"net/url"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/profile"
)

type profileHandlers struct {
	accounts *auth.Service
	service  *profile.Service
}

func (h profileHandlers) handleAvailability(c *gin.Context) {
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["handle"]) != 1 {
		writeProfileError(c, profile.ErrInvalidRequest)
		return
	}
	available, err := h.service.HandleAvailable(c.Request.Context(), query.Get("handle"))
	if err != nil {
		writeProfileError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"available": available})
}

func (h profileHandlers) getOwn(c *gin.Context) {
	h.get(c, c.MustGet(authenticatedUser).(auth.User).ID)
}

func (h profileHandlers) getPublic(c *gin.Context) {
	id, ok := parsePositiveID(c.Param("userId"))
	if !ok {
		writeProfileError(c, profile.ErrInvalidRequest)
		return
	}
	h.get(c, id)
}

func (h profileHandlers) get(c *gin.Context, userID int64) {
	p, err := h.service.GetByUserID(c.Request.Context(), userID)
	if err != nil {
		writeProfileError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"profile": p})
}

func (h profileHandlers) update(c *gin.Context) {
	input, ok := decodeRequestObject[profile.Identity](c.Request.Body, false)
	if !ok {
		writeProfileError(c, profile.ErrInvalidRequest)
		return
	}
	userID := c.MustGet(authenticatedUser).(auth.User).ID
	p, err := h.service.Update(c.Request.Context(), userID, *input)
	if err != nil {
		writeProfileError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"profile": p})
}

func writeProfileError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, profile.ErrInvalidRequest):
		writeError(c, http.StatusBadRequest, "invalid_request", "资料或请求格式不正确")
	case errors.Is(err, profile.ErrHandleTaken):
		writeError(c, http.StatusConflict, "handle_taken", "该公开 ID 已被占用")
	case errors.Is(err, profile.ErrHandleImmutable):
		writeError(c, http.StatusConflict, "handle_immutable", "公开 ID 设定后不能修改")
	case errors.Is(err, profile.ErrNotFound):
		writeError(c, http.StatusNotFound, "profile_not_found", "资料不存在")
	default:
		log.Printf("profile request failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}
