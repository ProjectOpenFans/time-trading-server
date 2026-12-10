package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sellerprofile"
)

func RegisterProfileCommands(router *gin.Engine, accounts *auth.Service, commands *sellerprofile.Commands) {
	group := router.Group("/api/profile/commands", checkOrigin(), requireAuth(accounts, writeAuthError))
	group.POST("", profileCommand(commands.Run))
	group.POST("/undo", profileCommand(commands.Undo))
}

func profileCommand[T any](run func(context.Context, int64, T) (sellerprofile.CommandResult, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		in, ok := decodeRequestObject[T](http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20), false)
		if !ok || !emptyQuery(c.Request.URL.RawQuery) {
			writeError(c, 400, "invalid_request", "请检查个人页指令的字段")
			return
		}
		result, err := run(c.Request.Context(), c.MustGet(authenticatedUser).(auth.User).ID, *in)
		switch {
		case err == nil:
			c.JSON(200, result)
		case errors.Is(err, sellerprofile.ErrCommandInput):
			writeError(c, 400, "invalid_request", "请填写本次指令和有效的请求编号")
		case errors.Is(err, sellerprofile.ErrCommandID):
			writeError(c, 409, "command_id_conflict", "这个编号已用于另一条指令")
		case errors.Is(err, sellerprofile.ErrUndoUnavailable):
			writeError(c, 409, "undo_unavailable", "这条指令已无法撤销，请查看最新回执")
		case errors.Is(err, sellerprofile.ErrUndoConflict):
			writeError(c, 409, "undo_conflict", "这条指令涉及的资料或预约已变化，已保留当前内容")
		case errors.Is(err, profile.ErrListingRequired):
			writeListingError(c, err)
		case errors.Is(err, files.ErrInvalid):
			writeFileError(c, err)
		default:
			writeModelRequestError(c, err)
		}
	}
}
