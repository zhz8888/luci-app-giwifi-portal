// Package cmd 实现 giwifi-portal 的命令行入口。
package cmd

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/daemon"
)

// Execute 启动带信号处理的应用并返回进程退出码。
func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := daemon.NewApp(daemon.Options{})
	code := app.Execute(ctx, os.Args[1:])
	stop()
	return code
}
