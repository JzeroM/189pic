package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/JzeroM/189pic/internal/emby"
)

var version = "0.1.0-dev"

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func main() {
	dataDir := envOr("DATA_DIR", "./data-emby")
	strmDir := envOr("STRM_DIR", "./emby-strm")
	adminPort := envInt("EMBY_ADMIN_PORT", envInt("PORT", 9999))
	clientPort := envInt("EMBY_CLIENT_PORT", 6666)

	st, err := emby.Open(dataDir, strmDir)
	if err != nil {
		log.Fatalf("打开 emby 模块数据库失败: %v", err)
	}
	defer st.Close()

	// Optional env overrides for local deployment convenience.
	rebuildNeeded := false
	curCfg := st.Config()
	if filepath.Clean(curCfg.STRMDir) != filepath.Clean(strmDir) {
		_ = st.SaveConfig(func(c *emby.Config) { c.STRMDir = strmDir })
		rebuildNeeded = true
	}
	if v := strings.TrimSpace(os.Getenv("EMBY_PLAY_BASE_URL")); v != "" {
		u, err := emby.NormalizeBaseURL(v)
		if err != nil {
			log.Fatalf("EMBY_PLAY_BASE_URL 无效: %v", err)
		}
		if curCfg.PlayBaseURL != u {
			rebuildNeeded = true
		}
		_ = st.SaveConfig(func(c *emby.Config) { c.PlayBaseURL = u })
	}
	if v := strings.TrimSpace(os.Getenv("EMBY_BACKEND_URL")); v != "" {
		u, err := emby.NormalizeBackendURL(v)
		if err != nil {
			log.Fatalf("EMBY_BACKEND_URL 无效: %v", err)
		}
		_ = st.SaveConfig(func(c *emby.Config) { c.BackendURL = u })
	}

	svc, err := emby.NewService(st, adminPort, clientPort)
	if err != nil {
		log.Fatalf("初始化 emby 模块失败: %v", err)
	}
	if rebuildNeeded {
		if n := svc.RebuildSTRMs(); n > 0 {
			log.Printf("已按最新模块访问地址/STRM 目录重建 %d 个 STRM", n)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	svc.StartScheduler(ctx)

	adminSrv := &http.Server{Addr: fmt.Sprintf(":%d", adminPort), Handler: svc.AdminHandler(), ReadHeaderTimeout: 20 * time.Second}
	clientSrv := &http.Server{Addr: fmt.Sprintf(":%d", clientPort), Handler: svc.ClientHandler(), ReadHeaderTimeout: 20 * time.Second}
	errCh := make(chan error, 2)
	go func() {
		log.Printf("189pic emby 模块 %s 管理/STRM 服务启动: http://0.0.0.0:%d (data=%s strm=%s)", version, adminPort, filepath.Clean(dataDir), filepath.Clean(strmDir))
		if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("管理端口 %d 启动失败: %w", adminPort, err)
		}
	}()
	go func() {
		log.Printf("189pic emby 模块客户端反代/302 服务启动: http://0.0.0.0:%d -> Emby 后端 %s", clientPort, st.Config().BackendURL)
		if err := clientSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("客户端端口 %d 启动失败: %w", clientPort, err)
		}
	}()

	select {
	case <-ctx.Done():
		log.Printf("正在关闭 emby 模块…")
	case err := <-errCh:
		log.Printf("服务异常退出: %v", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = adminSrv.Shutdown(shutdownCtx)
	_ = clientSrv.Shutdown(shutdownCtx)
}
