package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/auth"
	"time-trading-server/internal/inspiration"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
)

func RegisterInspirations(router *gin.Engine, accounts *auth.Service, service *inspiration.Service) {
	router.POST("/api/home/inspirations", checkOrigin(), inspirationRequest(accounts, service.Generate))
	router.POST("/api/listing/intake", checkOrigin(), inspirationRequest(accounts, service.StartListing))
	router.POST("/api/listing/valuation", checkOrigin(), inspirationRequest(accounts, service.ValueListing))
}

func inspirationRequest[In, Out any](accounts *auth.Service, run func(context.Context, int64, In) (Out, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		var userID int64
		if cookie, err := c.Request.Cookie(sessionCookie); err == nil {
			user, err := accounts.Authenticate(c.Request.Context(), cookie.Value)
			if err != nil {
				writeAuthError(c, err)
				return
			}
			userID = user.ID
		}
		input, ok := decodeRequestObject[In](http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20), false)
		if !ok || !emptyQuery(c.Request.URL.RawQuery) {
			writeInspirationError(c, inspiration.ErrInvalidRequest)
			return
		}
		result, err := run(c.Request.Context(), userID, *input)
		if err != nil {
			writeInspirationError(c, err)
			return
		}
		c.JSON(http.StatusOK, result)
	}
}

func writeInspirationError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, inspiration.ErrInvalidRequest):
		writeError(c, http.StatusBadRequest, "invalid_request", "请检查灵感或上架请求的字段")
	case errors.Is(err, profile.ErrAlreadyListed), errors.Is(err, profile.ErrListingTags):
		writeListingError(c, err)
	default:
		writeModelRequestError(c, err)
	}
}

func writeModelRequestError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, llm.ErrNotConfigured):
		writeError(c, http.StatusServiceUnavailable, "llm_not_configured", "尚未配置模型服务")
	case errors.Is(err, context.DeadlineExceeded):
		writeError(c, http.StatusGatewayTimeout, "llm_timeout", "模型请求超时，请重试")
	case errors.Is(err, context.Canceled):
		writeError(c, http.StatusRequestTimeout, "llm_request_canceled", "请求已取消")
	case errors.Is(err, agent.ErrInvalidOutput), errors.Is(err, agent.ErrOutputTruncated), errors.Is(err, llm.ErrInvalidResponse):
		log.Printf("invalid agent output: %v", err)
		writeError(c, http.StatusBadGateway, "llm_invalid_response", "生成内容不完整，请重试")
	case errors.Is(err, llm.ErrUpstream):
		log.Printf("agent model failed: %v", err)
		writeError(c, http.StatusBadGateway, "llm_upstream_error", "模型服务请求失败，请重试")
	default:
		log.Printf("agent request failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}
