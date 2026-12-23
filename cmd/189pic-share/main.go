package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/shareweb"
	"github.com/JzeroM/189pic/internal/store"
	"golang.org/x/crypto/bcrypt"
)

var version = "0.1.0-dev"

func main() {
	dataDir := envOr("DATA_DIR", "./data-share")
	port := envOr("PORT", "9697")
	st, err := store.Open(filepath.Join(dataDir, "data.db"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "打开数据库失败: %v\n", err)
		os.Exit(1)
	}
	defer st.Close()

	cfg := st.Config()
	if cfg.AdminPasswordHash == "" {
		initial := envOr("ADMIN_PASSWORD", "admin")
		hash, err := bcrypt.GenerateFromPassword([]byte(initial), bcrypt.DefaultCost)
		if err != nil {
			fmt.Fprintf(os.Stderr, "初始化密码失败: %v\n", err)
			os.Exit(1)
		}
		if err := st.UpdateConfig(func(c *store.Config) { c.AdminPasswordHash = string(hash) }); err != nil {
			fmt.Fprintf(os.Stderr, "保存配置失败: %v\n", err)
			os.Exit(1)
		}
	}
	// Optional env defaults for initial setup only.
	if cfg.AdminPasswordHash != "" && envOr("TMDB_API_KEY", "") != "" && cfg.TMDBAPIKey == "" {
		_ = st.UpdateConfig(func(c *store.Config) { c.TMDBAPIKey = envOr("TMDB_API_KEY", "") })
	}
	if envOr("TMDB_PROXY", "") != "" && cfg.MetaProxy == "" {
		_ = st.UpdateConfig(func(c *store.Config) { c.MetaProxy = envOr("TMDB_PROXY", "") })
	}

	logs, err := logx.New(filepath.Join(dataDir, "logs"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化日志失败: %v\n", err)
		os.Exit(1)
	}
	defer logs.Close()
	logs.Info(0, "189pic-share %s 启动（独立转存模块），数据目录 %s", version, dataDir)

	server := shareweb.New(st, logs)
	httpServer := &http.Server{Addr: ":" + port, Handler: server.Handler(), ReadHeaderTimeout: 20 * time.Second}
	go func() {
		logs.Info(0, "转存模块 Web 控制台已启动: http://0.0.0.0:%s", port)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logs.Error(0, "HTTP 服务异常退出: %v", err)
			os.Exit(1)
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	logs.Info(0, "正在关闭…")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
