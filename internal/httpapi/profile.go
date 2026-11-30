package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/profile"
)

type profileHandlers struct {
	service *profile.Service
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

func decodeProfile(body io.Reader) (profile.Input, error) {
	var request struct {
		profile.Input
		Bio json.RawMessage `json:"bio"`
	}
	if !decodeJSONBody(body, &request) {
		return profile.Input{}, profile.ErrInvalidRequest
	}
	if request.Bio != nil {
		if bytes.Equal(request.Bio, []byte("null")) {
			return profile.Input{}, profile.ErrInvalidRequest
		}
		if err := json.Unmarshal(request.Bio, &request.Input.Bio); err != nil {
			return profile.Input{}, profile.ErrInvalidRequest
		}
	}
	return request.Input, nil
}

func (h profileHandlers) upsert(c *gin.Context) {
	input, err := decodeProfile(c.Request.Body)
	if err != nil {
		writeProfileError(c, err)
		return
	}
	userID := c.MustGet(authenticatedUser).(auth.User).ID
	p, created, err := h.service.Upsert(c.Request.Context(), userID, input)
	if err != nil {
		writeProfileError(c, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	c.JSON(status, gin.H{"profile": p})
}

func writeProfileError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, profile.ErrInvalidRequest):
		writeError(c, http.StatusBadRequest, "invalid_request", "资料或请求格式不正确")
	case errors.Is(err, profile.ErrNotFound):
		writeError(c, http.StatusNotFound, "profile_not_found", "资料不存在")
	default:
		log.Printf("profile request failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}
