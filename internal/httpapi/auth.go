package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/conversation"
)

const sessionCookie = "session_id"
const authenticatedUser = "authenticatedUser"

type authHandlers struct {
	service      *auth.Service
	secureCookie bool
}

func checkOrigin() gin.HandlerFunc {
	protection := http.NewCrossOriginProtection()
	return func(c *gin.Context) {
		if err := protection.Check(c.Request); err != nil {
			writeError(c, http.StatusForbidden, "cross_origin_denied", "不允许跨源请求")
			return
		}
		c.Next()
	}
}

func (h authHandlers) startSession(status int, issue func(context.Context, auth.Credentials, auth.GuestClaim) (auth.Session, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		var input auth.Credentials
		decoder := json.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			writeAuthError(c, auth.ErrInvalidRequest)
			return
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			writeAuthError(c, auth.ErrInvalidRequest)
			return
		}
		guests := conversationGuestCookies(c.Request)
		var claim auth.GuestClaim
		if len(guests) > 0 {
			tokens := cookieValues(guests)
			claim = func(ctx context.Context, tx *sql.Tx, userID int64) error {
				return conversation.ClaimGuests(ctx, tx, userID, tokens)
			}
		}
		session, err := issue(c.Request.Context(), input, claim)
		if err != nil {
			writeAuthError(c, err)
			return
		}
		h.setSessionCookie(c, session.Token, int(auth.SessionLifetime/time.Second))
		for _, guest := range guests {
			setConversationCookie(c, guest.Name, "", -1, h.secureCookie)
		}
		c.JSON(status, gin.H{"user": session.User})
	}
}

func requireAuth(accounts *auth.Service, onError func(*gin.Context, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		user, err := accounts.Authenticate(c.Request.Context(), sessionToken(c))
		if err != nil {
			onError(c, err)
			return
		}
		c.Set(authenticatedUser, user)
		c.Next()
	}
}

func currentUser(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"user": c.MustGet(authenticatedUser)})
}

func (h authHandlers) logout(c *gin.Context) {
	if err := h.service.Logout(c.Request.Context(), sessionToken(c)); err != nil {
		writeAuthError(c, err)
		return
	}
	h.setSessionCookie(c, "", -1)
	c.Status(http.StatusNoContent)
}

func sessionToken(c *gin.Context) string {
	cookie, err := c.Request.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (h authHandlers) setSessionCookie(c *gin.Context, token string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: h.secureCookie, SameSite: http.SameSiteLaxMode,
	})
}

func writeAuthError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, auth.ErrInvalidRequest):
		writeError(c, http.StatusBadRequest, "invalid_request", "邮箱、密码或请求格式不正确")
	case errors.Is(err, auth.ErrEmailTaken):
		writeError(c, http.StatusConflict, "email_taken", "该邮箱已注册")
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeError(c, http.StatusUnauthorized, "invalid_credentials", "邮箱或密码错误")
	case errors.Is(err, auth.ErrUnauthorized):
		writeError(c, http.StatusUnauthorized, "unauthorized", "请先登录")
	default:
		log.Printf("authentication request failed: %v", err)
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}
}
