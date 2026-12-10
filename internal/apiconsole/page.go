package apiconsole

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/uitheme"
)

//go:embed web
var webFiles embed.FS

type matchingExample struct {
	ID                 int64
	Title, Email, Kind string
}

type pageData struct {
	MatchingExamples []matchingExample
	HomeExamples     []requestExample
	ProfileExamples  []requestExample
	Password         string
	Accounts         []auth.User
	Cities           []string
	Bookings         []booking.Summary
	LLMExamples      []llmExample
	Conversations    []conversationExample
}

func Enable(ctx context.Context, db *sql.DB, router *gin.Engine, accounts *auth.Service, profiles *profile.Service, calendars *calendar.Service, bookings *booking.Service, requests *buyrequest.Service, conversations *conversation.Service, store *files.COS) error {
	examples, err := seedTestData(ctx, db, accounts, profiles, calendars, bookings, requests, conversations, store)
	if err != nil {
		return fmt.Errorf("seed in-memory database: %w", err)
	}
	if err := registerPage(router, examples, conversations); err != nil {
		return fmt.Errorf("prepare API Console: %w", err)
	}
	return nil
}

func registerPage(router *gin.Engine, examples pageData, chats *conversation.Service) error {
	examples.Cities = profile.SupportedCities()
	page, err := template.ParseFS(webFiles, "web/index.html")
	if err != nil {
		return err
	}
	ids := make([]int64, 0, len(examples.Conversations))
	for _, sample := range examples.Conversations {
		ids = append(ids, sample.ID)
	}
	router.Match([]string{http.MethodGet, http.MethodHead}, "/api-console", func(c *gin.Context) {
		current := examples
		if len(ids) > 0 {
			existing, err := chats.ExistingIDs(c.Request.Context(), ids)
			if err != nil {
				log.Printf("read console examples: %v", err)
				c.Status(http.StatusInternalServerError)
				return
			}
			current.Conversations = nil
			for _, sample := range examples.Conversations {
				if existing[sample.ID] {
					current.Conversations = append(current.Conversations, sample)
				}
			}
		}
		var rendered bytes.Buffer
		if err := page.Execute(&rendered, current); err != nil {
			log.Printf("render API Console: %v", err)
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Header("Cache-Control", "no-store")
		http.ServeContent(c.Writer, c.Request, "index.html", time.Time{}, bytes.NewReader(rendered.Bytes()))
	})
	for _, name := range []string{"app.css", "app.js", "files.js", "llm.js", "conversation.js", "trade-room.js", "room-draft.js", "booking.js", "home.js", "profile-command.js"} {
		router.StaticFileFS("/api-console/"+name, "web/"+name, http.FS(webFiles))
	}
	router.StaticFileFS("/api-console/theme.css", "theme.css", http.FS(uitheme.Files))
	return nil
}
