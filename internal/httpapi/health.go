package httpapi

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

func health(db *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()

		if err := db.PingContext(ctx); err != nil {
			log.Printf("database health check failed: %v", err)
			writeError(c, http.StatusServiceUnavailable, "database_unavailable", "数据库暂不可用")
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	}
}
