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

	"github.com/JzeroM/189pic/internal/backup"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/syncer"
	"github.com/JzeroM/189pic/internal/web"
	"golang.org/x/crypto/bcrypt"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "0.1.0-dev"

func main() {
	dataDir := envOr("DATA_DIR", "./data")
	if err := backup.ApplyPendingRestore(dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "应用待还原备份失败: %v\n", err)
		os.Exit(1)
	}
	port := envOr("PORT", "9696")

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
		if err := st.UpdateConfig(func(c *store.Config) {
			c.AdminPasswordHash = string(hash)
		}); err != nil {
			fmt.Fprintf(os.Stderr, "保存配置失败: %v\n", err)
			os.Exit(1)
		}
	}

	logs, err := logx.New(filepath.Join(dataDir, "logs"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化日志失败: %v\n", err)
		os.Exit(1)
	}
	defer logs.Close()

	logs.Info(0, "Quark2Tianyi CAS %s 启动，数据目录 %s", version, dataDir)
	if bcrypt.CompareHashAndPassword([]byte(st.Config().AdminPasswordHash), []byte("admin")) == nil {
		logs.Warn(0, "当前管理密码为默认的 admin，请登录后立即修改")
	}

	engine := syncer.New(st, logs)
	server := web.New(st, logs, engine)
	server.BackupService().SetVersion(version)
	restartCh := make(chan struct{}, 1)
	server.BackupService().SetRestart(func() {
		select {
		case restartCh <- struct{}{}:
		default:
		}
	})
	server.BackupService().StartScheduler()
	httpServer := &http.Server{
		Addr:              ":" + port,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 20 * time.Second,
	}

	go func() {
		logs.Info(0, "Web 控制台已启动: http://0.0.0.0:%s", port)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logs.Error(0, "HTTP 服务异常退出: %v", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	restarting := false
	select {
	case <-stop:
	case <-restartCh:
		restarting = true
	}
	logs.Info(0, "正在关闭…")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
	if restarting {
		// Restore has been staged: re-exec the binary so every in-memory
		// scheduler/client/config cache reloads from the restored database.
		logs.Close()
		_ = st.Close()
		exe, err := os.Executable()
		if err != nil || exe == "" {
			exe = os.Args[0]
		}
		if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
			fmt.Fprintf(os.Stderr, "自动重启失败，请手动重启服务: %v\n", err)
			os.Exit(1)
		}
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
