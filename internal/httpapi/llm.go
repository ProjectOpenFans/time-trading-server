package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/llm"
)

func completeLLM(client *llm.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		var input llm.Request
		if !decodeJSONBody(http.MaxBytesReader(c.Writer, c.Request.Body, 48<<20), &input) {
			writeError(c, http.StatusBadRequest, "invalid_request", "模型请求格式不正确或请求体超过 48 MiB")
			return
		}
		result, err := client.Complete(c.Request.Context(), input)
		switch {
		case err == nil:
			c.JSON(http.StatusOK, result)
		case errors.Is(err, llm.ErrNotConfigured):
			writeError(c, http.StatusServiceUnavailable, "llm_not_configured", "请在服务端设置 LLM_API_KEY 后重启联调服务")
		case errors.Is(err, llm.ErrInvalidRequest):
			writeError(c, http.StatusBadRequest, "invalid_request", "请检查消息、函数声明、非流式设置及额外参数是否冲突")
		case errors.Is(err, context.Canceled):
			writeError(c, http.StatusRequestTimeout, "llm_request_canceled", "模型请求已取消")
		case errors.Is(err, context.DeadlineExceeded):
			writeError(c, http.StatusGatewayTimeout, "llm_timeout", "模型请求超时")
		case errors.Is(err, llm.ErrInvalidResponse):
			log.Printf("invalid LLM response: %v", err)
			writeError(c, http.StatusBadGateway, "llm_invalid_response", "模型返回的结果不完整或格式不正确")
		default:
			log.Printf("LLM request failed: %v", err)
			writeError(c, http.StatusBadGateway, "llm_upstream_error", "模型服务请求失败")
		}
	}
}
