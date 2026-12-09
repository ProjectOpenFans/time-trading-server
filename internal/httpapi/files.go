package httpapi

import (
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/files"
)

func RegisterFiles(router *gin.Engine, accounts *auth.Service, service *files.Service) {
	h := fileHandlers{service}
	private := router.Group("/api/uploads", checkOrigin(), requireAuth(accounts, writeAuthError))
	private.POST("", h.create)
	private.POST("/:fileId/complete", h.complete)
	drafts := router.Group("/api/buy-requests/:id/uploads", checkOrigin(), identifyBuyRequestOwner(accounts))
	drafts.POST("", h.create)
	drafts.POST("/:fileId/complete", h.complete)
	router.GET("/api/buy-requests/files/:fileId", identifyBuyRequestOwner(accounts), h.read)
	router.GET("/api/files/:fileId", identifyBuyRequestOwner(accounts), h.read)
	router.GET("/api/files/default-avatar", func(c *gin.Context) {
		c.Header("Cache-Control", "public, max-age=86400")
		c.Data(http.StatusOK, "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="32" fill="#e4e9ed"/><g fill="#71818e"><circle cx="32" cy="23" r="11"/><path d="M12 53c1-19 39-19 40 0"/></g></svg>`))
	})
}

type fileHandlers struct{ service *files.Service }

func fileScope(c *gin.Context) (files.Scope, bool) {
	if u, ok := c.Get(authenticatedUser); ok {
		return files.Scope{UserID: u.(auth.User).ID}, true
	}
	o := requestOwner(c)
	a := files.Scope{UserID: o.UserID, GuestHashes: auth.GuestHashesJSON(o.GuestTokens)}
	if id := c.Param("id"); id != "" {
		var ok bool
		if a.DraftID, ok = parsePositiveID(id); !ok {
			writeFileError(c, files.ErrInvalid)
			return files.Scope{}, false
		}
	}
	return a, true
}

func (h fileHandlers) create(c *gin.Context) {
	a, ok := fileScope(c)
	if !ok {
		return
	}
	in, ok := decodeRequestObject[files.Input](c.Request.Body, false)
	if !ok {
		writeFileError(c, files.ErrInvalid)
		return
	}
	r, err := h.service.Create(c.Request.Context(), a, *in)
	if err != nil {
		writeFileError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, r)
}

func (h fileHandlers) complete(c *gin.Context) {
	a, ok := fileScope(c)
	if !ok {
		return
	}
	if _, ok := decodeRequestObject[struct{}](c.Request.Body, true); !ok {
		writeFileError(c, files.ErrInvalid)
		return
	}
	f, err := h.service.Complete(c.Request.Context(), a, c.Param("fileId"))
	if err != nil {
		writeFileError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"file": f})
}

func (h fileHandlers) read(c *gin.Context) {
	a, ok := fileScope(c)
	if !ok {
		return
	}
	out, err := h.service.Read(c.Request.Context(), a, c.Param("fileId"), c.Query("download") == "1")
	if err != nil {
		writeFileError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	if out.Location != "" {
		c.Redirect(http.StatusTemporaryRedirect, out.Location)
		return
	}
	defer out.Body.Close()
	c.DataFromReader(http.StatusOK, out.SizeBytes, out.ContentType, out.Body, nil)
}

func writeFileError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, files.ErrInvalid):
		writeError(c, 400, "invalid_file", "请核对文件用途、名称、格式和实际大小")
	case errors.Is(err, files.ErrNotFound):
		writeError(c, 404, "file_not_found", "文件或草稿不存在")
	case errors.Is(err, files.ErrExpired):
		writeError(c, 410, "upload_expired", "上传已过期，请重新选择文件")
	case errors.Is(err, files.ErrPending):
		writeError(c, 409, "upload_incomplete", "请先完成文件上传")
	case errors.Is(err, files.ErrQuota):
		writeError(c, 429, "upload_limit", "该草稿短时间内上传过多，请稍后重试")
	case errors.Is(err, files.ErrUnavailable):
		log.Printf("file storage: %v", err)
		writeError(c, 503, "file_storage_unavailable", "文件存储暂不可用")
	default:
		log.Printf("file operation: %v", err)
		writeError(c, 500, "internal_error", "服务器内部错误")
	}
}
