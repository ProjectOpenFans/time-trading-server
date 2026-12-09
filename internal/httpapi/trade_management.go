package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/trademanagement"
)

func tradeParams(raw string, summary bool) (trademanagement.Filter, error) {
	f := trademanagement.Filter{Limit: 20}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return f, trademanagement.ErrInvalid
	}
	for k, vs := range v {
		if len(vs) != 1 || vs[0] == "" || (summary && k != "role") {
			return f, trademanagement.ErrInvalid
		}
		switch k {
		case "role":
			f.Role = vs[0]
		case "group":
			f.Group = vs[0]
		case "q":
			f.Query = vs[0]
		case "sort":
			f.Sort = vs[0]
		case "cursor":
			f.Cursor = vs[0]
		case "limit":
			n, ok := parseListLimit(vs[0], 50)
			if !ok {
				return f, trademanagement.ErrInvalid
			}
			f.Limit = n
		default:
			return f, trademanagement.ErrInvalid
		}
	}
	return f, nil
}

func tradeResponse(c *gin.Context, value any, err error) {
	switch {
	case err == nil:
		c.JSON(http.StatusOK, value)
	case errors.Is(err, trademanagement.ErrInvalid):
		writeError(c, 400, "invalid_request", "交易管理查询参数无效")
	case errors.Is(err, trademanagement.ErrNotFound):
		writeError(c, 404, "buy_request_not_found", "未找到这份买入委托")
	case errors.Is(err, trademanagement.ErrRevisionConflict):
		writeError(c, http.StatusConflict, "buy_request_revision_conflict", "委托已更新，请刷新后重试")
	default:
		log.Printf("trade management: %v", err)
		writeError(c, 500, "internal_error", "服务器内部错误")
	}
}

func tradeQuery[T any](summary bool, query func(context.Context, int64, trademanagement.Filter) (T, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		f, err := tradeParams(c.Request.URL.RawQuery, summary)
		if err != nil {
			tradeResponse(c, nil, err)
			return
		}
		v, err := query(c.Request.Context(), c.MustGet(authenticatedUser).(auth.User).ID, f)
		tradeResponse(c, v, err)
	}
}

func registerTradeManagement(routes *gin.RouterGroup, s *trademanagement.Service) {
	routes.GET("/bookings", tradeQuery(false, s.Bookings))
	routes.GET("/buy-requests", tradeQuery(false, s.BuyRequests))
	routes.GET("/summary", tradeQuery(true, func(ctx context.Context, u int64, f trademanagement.Filter) (trademanagement.Summary, error) {
		return s.Summary(ctx, u, f.Role)
	}))
	routes.GET("/buy-requests/:id", func(c *gin.Context) {
		id, ok := parsePositiveID(c.Param("id"))
		if !ok || !emptyQuery(c.Request.URL.RawQuery) {
			tradeResponse(c, nil, trademanagement.ErrInvalid)
			return
		}
		value, err := s.Detail(c.Request.Context(), c.MustGet(authenticatedUser).(auth.User).ID, id)
		tradeResponse(c, value, err)
	})
}
