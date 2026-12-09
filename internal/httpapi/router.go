package httpapi

import (
	"database/sql"
	"net/http"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/trademanagement"
)

func NewRouter(db *sql.DB, service *auth.Service, profiles *profile.Service, calendars *calendar.Service, bookings *booking.Service, requests *buyrequest.Service, secureCookie bool) *gin.Engine {
	return NewRouterWithConversations(db, service, profiles, calendars, bookings, requests, conversation.NewService(db), secureCookie)
}

func NewRouterWithConversations(db *sql.DB, service *auth.Service, profiles *profile.Service, calendars *calendar.Service, bookings *booking.Service, requests *buyrequest.Service, conversations *conversation.Service, secureCookie bool) *gin.Engine {
	router := gin.New()
	router.ForwardedByClientIP = false
	router.HandleMethodNotAllowed = true
	router.Use(gin.Logger(), gin.CustomRecovery(func(c *gin.Context, _ any) {
		writeError(c, http.StatusInternalServerError, "internal_error", "服务器内部错误")
	}))
	router.NoRoute(func(c *gin.Context) {
		writeError(c, http.StatusNotFound, "not_found", "请求的接口不存在")
	})
	router.NoMethod(func(c *gin.Context) {
		writeError(c, http.StatusMethodNotAllowed, "method_not_allowed", "请求方法不受支持")
	})
	router.GET("/healthz", health(db))

	handlers := authHandlers{service: service, secureCookie: secureCookie}
	authenticated := requireAuth(service, writeAuthError)
	trades := trademanagement.New(db)
	registerTradeManagement(router.Group("/api/trade-management", authenticated), trades)
	routes := router.Group("/api/auth")
	writes := routes.Group("", checkOrigin())
	writes.POST("/register", startSession(handlers, http.StatusCreated, service.RegisterWithClaim))
	writes.POST("/login", startSession(handlers, http.StatusOK, service.LoginWithClaim))
	writes.POST("/logout", handlers.logout)
	routes.GET("/me", authenticated, currentUser)

	profileAPI := profileHandlers{service: profiles, accounts: service}
	router.GET("/api/handles/availability", profileAPI.handleAvailability)
	router.GET("/api/profile", authenticated, profileAPI.getOwn)
	router.PUT("/api/profile", checkOrigin(), authenticated, profileAPI.update)
	router.GET("/api/users", profileAPI.list)
	router.GET("/api/users/search", profileAPI.search)
	router.GET("/api/users/:userId/profile", profileAPI.getPublic)

	listingAPI := listingHandlers{service: profiles}
	router.GET("/api/listing", authenticated, listingAPI.get)
	listingWrites := router.Group("/api/listing", checkOrigin(), authenticated)
	listingWrites.POST("", listingAPI.create)
	listingWrites.PATCH("", listingAPI.update)

	calendarAPI := calendarHandlers{service: calendars}
	router.GET("/api/calendar", authenticated, calendarAPI.getOwn)
	router.GET("/api/users/:userId/calendar", calendarAPI.getPublic)
	calendarWrites := router.Group("/api/calendar", checkOrigin(), authenticated, requireListing(profiles))
	calendarWrites.POST("/availabilities", calendarAPI.create)
	calendarWrites.PUT("/availabilities/:availabilityId", calendarAPI.update)
	calendarWrites.DELETE("/availabilities/:availabilityId", calendarAPI.delete)
	calendarWrites.PUT("/date-overrides", calendarAPI.setDateOverride)

	requestAPI := buyRequestHandlers{service: requests, secureCookie: secureCookie}
	buyRequests := router.Group("/api/buy-requests", identifyBuyRequestOwner(service))
	buyRequests.GET("", requestAPI.list)
	buyRequests.GET("/:id", requestAPI.get)
	requestWrites := buyRequests.Group("", checkOrigin())
	requestWrites.POST("", requestAPI.create)
	requestWrites.PATCH("/:id", requestAPI.update)
	requestWrites.POST("/:id/publish", requestAPI.publish)
	requestWrites.DELETE("/:id", requestAPI.delete)
	router.POST("/api/buy-requests/:id/reissue", checkOrigin(), authenticated, reissue(trades))
	router.POST("/api/buy-requests/:id/cancel", checkOrigin(), authenticated, cancelRequest(trades))
	router.PATCH("/api/buy-requests/:id/matching", checkOrigin(), authenticated, updateMatching(trades))

	registerConversations(router, service, conversations, secureCookie)

	bookingAPI := bookingHandlers{service: bookings}
	bookingRoutes := router.Group("/api/bookings")
	bookingRoutes.GET("", authenticated, bookingAPI.list)
	bookingRoutes.GET("/:bookingId", authenticated, bookingAPI.get)
	bookingWrites := bookingRoutes.Group("", checkOrigin(), authenticated)
	bookingRoutes.GET("/:bookingId/negotiation-draft", authenticated, bookingAPI.roomDraft)
	bookingWrites.PUT("/:bookingId/negotiation-draft", bookingAPI.editRoomDraft)
	bookingWrites.POST("/:bookingId/negotiation-draft/send", bookingAPI.publishRoomDraft)
	bookingRoutes.GET("/:bookingId/a2a-transcript", authenticated, bookingAPI.transcript)
	bookingWrites.POST("/:bookingId/contract-versions", bookingAPI.propose)
	bookingWrites.POST("/:bookingId/contract-versions/:versionNo/accept", bookingAPI.sign)
	bookingWrites.POST("/:bookingId/cancel", bookingDecision(bookings.Cancel))
	bookingWrites.POST("/:bookingId/complete", bookingDecision(bookings.Complete))
	bookingWrites.POST("/:bookingId/dispute", bookingAPI.openDispute)
	bookingWrites.POST("/:bookingId/dispute/proposals", bookingAPI.counter)
	bookingWrites.POST("/:bookingId/dispute/proposals/:roundNo/accept", bookingAPI.acceptProposal)
	bookingWrites.POST("/:bookingId/dispute/settle-equally", bookingDecision(bookings.SettleEqually))
	bookingWrites.POST("/:bookingId/rebook", rebook(requests))
	return router
}

func writeError(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, gin.H{"code": code, "message": message})
}

func RegisterConsoleLLM(router *gin.Engine, accounts *auth.Service, client *llm.Client) {
	router.POST("/api-console/llm/complete", checkOrigin(), requireAuth(accounts, writeAuthError), completeLLM(client))
}

func RegisterConsolePayment(router *gin.Engine, accounts *auth.Service, bookings *booking.Service) {
	router.POST("/api-console/bookings/:bookingId/simulate-payment", checkOrigin(), requireAuth(accounts, writeAuthError), bookingDecision(bookings.ConfirmPayment))
}

func registerConversations(router *gin.Engine, accounts *auth.Service, service *conversation.Service, secureCookie bool) {
	h := conversationHandlers{service: service, secureCookie: secureCookie}
	routes := router.Group("/api/conversations", identifyConversationActor(accounts))
	routes.GET("", h.list)
	routes.GET("/:id", h.get)
	routes.GET("/:id/messages", h.history)
	writes := routes.Group("", checkOrigin())
	writes.POST("", h.create)
	writes.DELETE("/:id", h.delete)
	writes.PUT("/:id/read", h.markRead)
	writes.POST("/:id/messages", h.send)
	writes.POST("/:id/messages/:messageId/retry", h.retry)
	writes.POST("/:id/actions", h.act)
}
