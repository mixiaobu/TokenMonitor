// responsive-server 是无头版 TokenMonitor 内置服务（响应式回归专用）：
// 与 internal/app 的生产接线一致（storage → mock 采集器 → hub → SSE →
// HTTP + 前端静态资源），但不打开 Wails 窗口、数据目录完全隔离。
//
// v1.0.1 起 demo_mode 恒为 false（契约 §6），因此这里把 mock 采集器
// 挂在 monitor.db 上灌演示历史：页面以「真实模式 + 有数据」的形态渲染，
// 引擎离线态也是布局矩阵的合法状态。
//
// 用法：go run ./tests/responsive-server -addr 127.0.0.1:9299 -data-dir <临时目录>
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/mock"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/server"
	"tokenmonitor/internal/storage"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9299", "监听地址")
	dataDir := flag.String("data-dir", filepath.Join(os.TempDir(), "tokenmonitor-responsive"), "数据目录（隔离，勿用 %APPDATA%）")
	flag.Parse()

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		log.Fatalf("创建数据目录失败: %v", err)
	}
	store := config.NewStore(*dataDir)
	if _, err := store.Load(); err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}

	db, err := storage.Open(filepath.Join(*dataDir, "monitor.db"))
	if err != nil {
		log.Fatalf("打开数据库失败: %v", err)
	}
	defer db.Close()

	col := mock.New(db, 20260101)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	col.Start(ctx)

	hub := collector.NewCollectorHub(col)
	sse := server.NewSSEHub(
		func() (int, int) { return store.CollectionIntervals() },
		func() bool { return store.DemoMode() },
		func() any { return hub.Snapshot() },
	)
	hub.AddListener(sse)
	hub.Start(ctx, store.CollectionIntervals)

	srv, err := server.New(server.Options{
		Addr:     *addr,
		StaticFS: os.DirFS("frontend/dist"),
		API: api.Deps{
			Cfg:      store,
			DB:       db,
			RealDB:   db,
			Hub:      hub,
			SSE:      sse,
			ProbeURL: "http://" + *addr + "/api/v1/health",
		},
		SSE: sse,
	})
	if err != nil {
		log.Fatalf("创建 HTTP 服务失败: %v", err)
	}

	log.Printf("responsive-server 监听 http://%s（数据目录 %s）", *addr, *dataDir)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("HTTP 服务失败: %v", err)
	}
}
