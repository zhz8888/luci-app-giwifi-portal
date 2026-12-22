package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWatchdogDeliversInterfaceNameEndingTmp 校验合法且以 .tmp 结尾的网卡名不会被临时文件规则吞掉。
func TestWatchdogDeliversInterfaceNameEndingTmp(t *testing.T) {
	p := newMockPortal(t)
	queueDir := filepath.Join(t.TempDir(), "queue")
	t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", queueDir)
	app, out := newTestApp(t, p, []testAccount{{name: "a1", iface: "wan.tmp", username: "u1", password: "p1", deviceType: "windows"}}, nil)
	acct := firstLoadedAccount(t, app)
	if !app.enqueueRelogin(acct) {
		t.Fatal("合法接口 wan.tmp 入队失败")
	}
	app.WatchdogInterval = 20 * time.Millisecond
	ch := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 1)
	go func() { app.runWatchdog(ctx, map[string]chan struct{}{"wan.tmp": ch}); done <- struct{}{} }()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		cancel()
		<-done
		t.Fatalf("watchdog 未投递 wan.tmp 触发: %s", out.String())
	}
	if !waitUntil(t, 2*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(queueDir, "wan.tmp"))
		return err != nil
	}) {
		cancel()
		<-done
		t.Fatal("watchdog 消费后未删除 wan.tmp 触发文件")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchdog 未随取消退出")
	}
	if !strings.Contains(out.String(), "Relogin request received: wan.tmp") {
		t.Fatalf("输出缺少 wan.tmp 收到请求提示:\n%s", out.String())
	}
}

// TestQueueTempNamespaceDoesNotCaptureFinalInterfaceKeys 校验临时文件命名空间与最终触发键互不重叠。
func TestQueueTempNamespaceDoesNotCaptureFinalInterfaceKeys(t *testing.T) {
	if isQueueTempName("wan.tmp") {
		t.Fatal("合法最终接口键 wan.tmp 不应被识别为临时文件")
	}
	if !isQueueTempName(queueTempPrefix + "wan.tmp=123456789") {
		t.Fatal("本插件命名格式的临时文件应被识别")
	}
	if !isQueueTempName(queueTempPrefix + "wan.tmp=abc") {
		t.Fatal("本插件保留前缀且队列键合法的临时名称应被识别")
	}
	if isQueueEntryName(queueTempPrefix + "wan.tmp=123456789") {
		t.Fatal("临时文件命名不得同时成为可投递的最终队列键")
	}
}
