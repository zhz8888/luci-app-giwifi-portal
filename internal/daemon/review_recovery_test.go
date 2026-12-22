package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/transport"
)

// businessInfoClient 把 authLogin 响应替换为指定业务失败 info，其余请求交由真实测试客户端。
type businessInfoClient struct {
	inner HTTPClient
	info  string
	hits  int
}

// Do 实现 HTTPClient：命中 authLogin 时返回带指定 info 的业务失败 JSON。
func (c *businessInfoClient) Do(ctx context.Context, req transport.Request) (*transport.Response, error) {
	if strings.Contains(req.URL, "/gportal/web/authLogin") {
		c.hits++
		body, _ := json.Marshal(map[string]any{"status": 0, "info": c.info})
		return &transport.Response{StatusCode: 200, Body: body}, nil
	}
	return c.inner.Do(ctx, req)
}

// ProbeTCP 透传给内部客户端。
func (c *businessInfoClient) ProbeTCP(ctx context.Context, address, iface string, timeout time.Duration) error {
	return c.inner.ProbeTCP(ctx, address, iface, timeout)
}

// TestForceReloginBusinessInfoCannotTriggerRecovery 校验 Portal 业务失败文案即使与内部展示标签相同也不能触发接口恢复。
func TestForceReloginBusinessInfoCannotTriggerRecovery(t *testing.T) {
	for _, info := range []string{loginFailureNetwork, reloginFailureIfaceUnavailable} {
		t.Run(info, func(t *testing.T) {
			p := newMockPortal(t)
			app, out := newTestApp(t, p, defaultTestAccounts(), nil)
			client := &businessInfoClient{inner: app.Client, info: info}
			app.Client = client
			stub := &fakeNet{ready: true}
			app.Net = stub
			acct := firstLoadedAccount(t, app)
			ok, got := app.forceRelogin(context.Background(), app.loadGlobal().BaseURL, acct, nil)
			if ok || got != info {
				t.Fatalf("业务失败应原样返回: ok=%v info=%q，期望 false/%q", ok, got, info)
			}
			recovers, waits, _ := stub.stats()
			if recovers != 0 || waits != 0 || client.hits != 1 {
				t.Fatalf("业务失败误触发恢复: recovers=%d waits=%d authHits=%d 输出:\n%s", recovers, waits, client.hits, out.String())
			}
		})
	}
}

// TestForceReloginCanceledCooldownDoesNotRecover 校验注销后冷却阶段被取消时不会触发接口恢复。
func TestForceReloginCanceledCooldownDoesNotRecover(t *testing.T) {
	p := newMockPortal(t)
	p.online = true
	app, _ := newTestApp(t, p, defaultTestAccounts(), nil)
	stub := &fakeNet{ready: true}
	app.Net = stub
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.Sleep = func(ctx context.Context, d time.Duration) error {
		cancel()
		return ctx.Err()
	}
	acct := firstLoadedAccount(t, app)
	ok, info := app.forceRelogin(ctx, app.loadGlobal().BaseURL, acct, nil)
	if ok || !strings.Contains(info, "context canceled") {
		t.Fatalf("取消应原样失败而不是记为网络恢复: ok=%v info=%q", ok, info)
	}
	recovers, waits, _ := stub.stats()
	if recovers != 0 || waits != 0 {
		t.Fatalf("取消重登误触发恢复: recovers=%d waits=%d", recovers, waits)
	}
}
