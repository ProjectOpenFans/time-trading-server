package agentportal

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/uitheme"
)

//go:embed web
var webFiles embed.FS

type problem struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (p *problem) Error() string   { return p.Message }
func invalid(msg string) *problem  { return &problem{400, "invalid_request", msg} }
func missing(msg string) *problem  { return &problem{404, "not_found", msg} }
func conflict(msg string) *problem { return &problem{409, "resource_conflict", msg} }

func classify(err error) *problem {
	var p *problem
	var timeout net.Error
	var violation *agent.ContractError
	switch {
	case errors.As(err, &p):
		return p
	case errors.As(err, &violation):
		if errors.Is(violation, agent.ErrInvalidRequest) {
			return invalid(violation.Error())
		}
		return &problem{502, "agent_invalid_output", violation.Error()}
	case errors.Is(err, context.Canceled):
		return &problem{408, "llm_request_canceled", "本轮请求已取消"}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return &problem{504, "llm_timeout", "模型请求超时"}
	case errors.Is(err, llm.ErrNotConfigured):
		return &problem{503, "llm_not_configured", "请检查 LLM_API_KEY 和本地模型配置后重启 Portal"}
	case errors.Is(err, agent.ErrAuthenticationRequired):
		return &problem{401, "unauthorized", "当前 Agent 使用了需要登录的能力"}
	case errors.Is(err, agent.ErrInvalidRequest), errors.Is(err, llm.ErrInvalidRequest):
		return invalid("请检查消息和模型参数")
	case errors.Is(err, agent.ErrInvalidToolArgs):
		return &problem{422, "invalid_tool_arguments", "工具入参无效 · " + err.Error()}
	case errors.Is(err, agent.ErrForbiddenToolCall), errors.Is(err, agent.ErrForbiddenSkill):
		return &problem{422, "tool_unavailable", "当前 Agent 未启用请求的工具或 Skill"}
	case errors.Is(err, agent.ErrOutputTruncated), errors.Is(err, llm.ErrTruncated):
		return &problem{502, "agent_output_truncated", "模型回复被截断"}
	case errors.Is(err, agent.ErrInvalidOutput), errors.Is(err, llm.ErrInvalidResponse):
		return &problem{502, "agent_invalid_output", "模型回复格式不正确"}
	case errors.Is(err, agent.ErrMaxStepsExceeded), errors.Is(err, agent.ErrMaxToolCallsExceeded):
		return &problem{502, "agent_step_limit_exceeded", "本轮达到模型或工具调用上限"}
	case errors.Is(err, llm.ErrUpstream):
		return &problem{502, "llm_upstream_error", "模型服务请求失败"}
	case errors.Is(err, fs.ErrExist):
		return conflict("目标文件已存在")
	case errors.Is(err, fs.ErrNotExist):
		return missing("缺少项目资源文件")
	default:
		log.Printf("agent portal: %v", err)
		return &problem{500, "internal_error", "读取或写入本地资源失败"}
	}
}

func fail(c *gin.Context, err error) {
	p := classify(err)
	c.AbortWithStatusJSON(p.Status, p)
}

func readBody(c *gin.Context, dst any) error {
	media, _, _ := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if media != "application/json" {
		return invalid("请使用 application/json")
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20))
	if err != nil || !utf8.Valid(raw) || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return invalid("需要有效的 UTF-8 JSON 对象，请求上限 4 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return invalid("请求字段无效 · " + err.Error())
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return invalid("请求中有多余的数据")
	}
	return nil
}

type Portal struct {
	http.Handler
	ws     workspace
	client agent.Completer
	clock  time.Time
	mu     sync.RWMutex
	chats  map[string]*conversation
}

func Open(dir string, client agent.Completer) (*Portal, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	p := &Portal{ws: workspace{root: root}, client: client, clock: time.Now(), chats: map[string]*conversation{}}
	if _, err := p.ws.snapshot(); err != nil {
		root.Close()
		return nil, fmt.Errorf("打开 Agent 资产目录: %w", err)
	}
	p.Handler = p.router()
	return p, nil
}

func (p *Portal) Close() error { return p.ws.root.Close() }

func localHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && ip.IsLoopback()
}

type revisionInput struct {
	Revision string `json:"revision"`
}
type promptInput struct {
	Revision string  `json:"revision"`
	Prompt   *string `json:"prompt"`
}
type settingsInput struct {
	Revision string          `json:"revision"`
	Config   json.RawMessage `json:"config"`
}
type createSceneInput struct {
	ID     string          `json:"id"`
	Config json.RawMessage `json:"config"`
	Prompt *string         `json:"prompt"`
}
type skillInput struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Body        string `json:"body"`
	Revision    string `json:"revision,omitempty"`
}
type fixtureInput struct {
	fixtureFile
	Revision string `json:"revision"`
}

func change[T any](p *Portal, operation func(*inventory, string, T) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		if id != "" && !resourceID(id) {
			fail(c, invalid("资源 ID 无效"))
			return
		}
		var input T
		if err := readBody(c, &input); err != nil {
			fail(c, err)
			return
		}
		p.ws.mu.Lock()
		defer p.ws.mu.Unlock()
		s, err := p.ws.snapshot()
		if err == nil {
			err = operation(s, id, input)
		}
		if err != nil {
			fail(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

func (p *Portal) router() *gin.Engine {
	r := gin.New()
	r.ForwardedByClientIP = false
	r.RedirectTrailingSlash = false
	origin := http.NewCrossOriginProtection()
	r.Use(gin.CustomRecovery(func(c *gin.Context, _ any) { fail(c, &problem{500, "internal_error", "服务器内部错误"}) }), func(c *gin.Context) {
		if !localHost(c.Request.Host) || origin.Check(c.Request) != nil {
			fail(c, &problem{403, "cross_origin_denied", "仅允许本机同源访问"})
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		c.Next()
	})
	r.NoRoute(func(c *gin.Context) { fail(c, missing("请求的资源不存在")) })
	r.GET("/api/workspace", func(c *gin.Context) {
		p.ws.mu.Lock()
		s, err := p.ws.snapshot()
		p.ws.mu.Unlock()
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(200, s)
	})
	r.POST("/api/scenes", change(p, func(s *inventory, _ string, in createSceneInput) error {
		if !resourceID(in.ID) {
			return invalid("Agent ID 无效")
		}
		return p.ws.saveScene(s, in.ID, "create", "", in.Config, in.Prompt)
	}))
	r.PUT("/api/scenes/:id/prompt", change(p, func(s *inventory, id string, in promptInput) error {
		return p.ws.saveScene(s, id, "prompt", in.Revision, nil, in.Prompt)
	}))
	r.PUT("/api/scenes/:id/settings", change(p, func(s *inventory, id string, in settingsInput) error {
		return p.ws.saveScene(s, id, "settings", in.Revision, in.Config, nil)
	}))
	for _, kind := range []string{"scenes", "skills"} {
		r.DELETE("/api/"+kind+"/:id", change(p, func(s *inventory, id string, in revisionInput) error {
			return p.ws.deleteAsset(s, kind, id, in.Revision)
		}))
	}
	skillWrite := change(p, func(s *inventory, id string, in skillInput) error {
		if !resourceID(in.ID) || id != "" && id != in.ID {
			return invalid("Skill ID 无效或与路径不符")
		}
		return p.ws.saveSkill(s, skillDoc{ID: in.ID, Description: in.Description, Body: in.Body, Revision: in.Revision}, id == "")
	})
	r.POST("/api/skills", skillWrite)
	r.PUT("/api/skills/:id", skillWrite)
	proposalWrite := change(p, func(s *inventory, id string, in proposalInput) error {
		create := id == ""
		if create {
			id = in.Name
		}
		doc, err := in.document()
		if err != nil {
			return err
		}
		return p.ws.saveTool(s, id, doc, create, true)
	})
	r.POST("/api/proposed-tools", proposalWrite)
	r.PUT("/api/proposed-tools/:id", proposalWrite)
	r.DELETE("/api/proposed-tools/:id", change(p, func(s *inventory, id string, in revisionInput) error {
		doc, ok := s.tool(id)
		if !ok || !doc.Proposed {
			return absentResource("工具提案", in.Revision)
		}
		if err := compareRevision(in.Revision, doc.Revision); err != nil {
			return err
		}
		if err := p.ws.checkRevision(in.Revision, proposalPath(id)); err != nil {
			return err
		}
		return p.ws.root.Remove(proposalPath(id))
	}))
	r.PUT("/api/tools/:id/fixtures", change(p, func(s *inventory, id string, in fixtureInput) error {
		return p.ws.saveTool(s, id, toolDoc{fixtureFile: in.fixtureFile, Revision: in.Revision}, false, false)
	}))
	r.POST("/api/conversations", p.createChat)
	r.POST("/api/conversations/:id/turns", p.send)
	assets, _ := fs.Sub(webFiles, "web")
	r.Match([]string{http.MethodGet, http.MethodHead}, "/", func(c *gin.Context) {
		http.ServeFileFS(c.Writer, c.Request, assets, "index.html")
	})
	r.StaticFileFS("/theme.css", "theme.css", http.FS(uitheme.Files))
	r.GET("/:file", func(c *gin.Context) {
		name := c.Param("file")
		if !fs.ValidPath(name) || name == "." {
			fail(c, missing("资源不存在"))
			return
		}
		http.ServeFileFS(c.Writer, c.Request, assets, name)
	})
	return r
}

func (p *Portal) createChat(c *gin.Context) {
	var input chatSetup
	if err := readBody(c, &input); err != nil {
		fail(c, err)
		return
	}
	p.ws.mu.Lock()
	s, err := p.ws.snapshot()
	p.ws.mu.Unlock()
	if err != nil {
		fail(c, err)
		return
	}
	chat, prompt, err := prepareConversation(s, input, p.clock)
	if err != nil {
		fail(c, err)
		return
	}
	id := rand.Text()
	p.mu.Lock()
	p.chats[id] = chat
	p.mu.Unlock()
	result := gin.H{"id": id, "system": prompt, "input": chat.input, "single_turn": chat.catalog.IsSingleTurn(chat.id)}
	if chat.fixed != nil {
		result["case"] = chat.fixed
	}
	c.JSON(201, result)
}

func (p *Portal) send(c *gin.Context) {
	var input struct {
		Message json.RawMessage `json:"message"`
	}
	if err := readBody(c, &input); err != nil {
		fail(c, err)
		return
	}
	p.mu.RLock()
	chat := p.chats[c.Param("id")]
	p.mu.RUnlock()
	if chat == nil {
		fail(c, missing("会话不存在，请重新开始试聊"))
		return
	}
	message := string(input.Message)
	if chat.input.Type == "string" {
		if err := json.Unmarshal(input.Message, &message); err != nil || string(input.Message) == "null" {
			fail(c, invalid("message 需要文本"))
			return
		}
	}
	reply, err := chat.run(c.Request.Context(), p.client, message)
	if err != nil {
		e := classify(err)
		c.JSON(e.Status, struct {
			*problem
			turnReply
		}{e, reply})
		return
	}
	c.JSON(200, reply)
}
