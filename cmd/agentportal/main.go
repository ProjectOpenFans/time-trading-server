package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/agentportal"
	"time-trading-server/internal/llm"
)

func main() {
	dir := flag.String("agent-dir", "internal/agent", "本地 Agent 资产目录")
	port := flag.String("port", "8081", "本机监听端口")
	flag.Parse()
	var model agent.Completer
	client, err := llm.NewClient(os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_API_KEY"), os.Getenv("LLM_MODEL"))
	if err != nil {
		log.Printf("模型配置无效，可继续编辑本地项目：%v", err)
	} else {
		model = client
	}
	portal, err := agentportal.Open(*dir, model)
	if err != nil {
		log.Fatal(err)
	}
	defer portal.Close()
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", *port))
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server := &http.Server{Handler: portal, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	log.Printf("Agent Portal · http://%s", listener.Addr())
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
		}
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}
}
