package wifimanage

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// statusJSON 生成 netifd 逻辑接口状态 JSON 夹具；wanName 固定为 giwifi_wwan_wan_a。
func statusJSON(up bool, l3, ipv4, gateway string) string {
	return fmt.Sprintf(`{"interface":"giwifi_wwan_wan_a","up":%t,"device":%q,"l3_device":%q,"ipv4-address":[{"address":%q,"mask":24}],"route":[{"target":"0.0.0.0","mask":0,"nexthop":%q}]}`, up, l3, l3, ipv4, gateway)
}

// portalUCI 返回含一个启用 wifi_wan 与一个账号绑定的测试配置文本。
func portalUCI(secret string) string {
	return strings.Join([]string{
		"config wifi_wan 'wan_a'",
		"\toption enabled '1'",
		"\toption radio 'radio0'",
		"\toption ssid 'Campus WiFi'",
		"\toption encryption 'psk2'",
		"\toption key '" + strings.ReplaceAll(secret, "'", "'\\''") + "'",
		"config account 'campus'",
		"\toption wifi_wan 'wan_a'",
		"\toption username 'u1'",
		"\toption password 'p1'",
		"",
	}, "\n")
}

// syncedWireless 返回已经与 portalUCI 的 wifi_wan 同步的测试 wireless 文件内容。
func syncedWireless() string {
	return strings.Join([]string{
		"config wifi-iface 'user_ap'",
		"\toption device 'radio0'",
		"config wifi-iface 'giwifi_sta_wan_a'",
		"\toption device 'radio0'",
		"\toption network 'giwifi_wwan_wan_a'",
		"\toption mode 'sta'",
		"\toption ssid 'Campus WiFi'",
		"\toption encryption 'psk2'",
		"\toption key 'p'\\''ass 123'",
		"\toption disabled '0'",
		"",
	}, "\n")
}

// syncedNetwork 返回已经同步的测试 network 文件内容。
func syncedNetwork() string {
	return strings.Join([]string{
		"config interface 'lan'",
		"\toption device 'br-lan'",
		"config interface 'giwifi_wwan_wan_a'",
		"\toption proto 'dhcp'",
		"",
	}, "\n")
}

// TestApplyWritesManagedUCIAndWaits 校验首次 Apply 生成插件段、删除遗留插件段、密码仅经 stdin 传递并等待就绪。
func TestApplyWritesManagedUCIAndWaits(t *testing.T) {
	dir := t.TempDir()
	const secret = "p'ass 123"
	mustWrite(t, filepath.Join(dir, "giwifi-portal"), portalUCI(secret))
	origWireless := "config wifi-iface 'user_ap'\n\toption device 'radio0'\nconfig wifi-iface 'giwifi_sta_old'\n\toption device 'radio1'\n"
	origNetwork := "config interface 'lan'\n\toption device 'br-lan'\nconfig interface 'giwifi_wwan_old'\n\toption proto 'static'\n"
	mustWrite(t, filepath.Join(dir, "wireless"), origWireless)
	mustWrite(t, filepath.Join(dir, "network"), origNetwork)
	var readyIface, readyPortal string
	fr := &fakeRunner{}
	fr.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		switch {
		case name == "uci" && len(args) == 1 && args[0] == "batch":
			return nil, nil
		case joined == "ubus call network reload":
			return nil, nil
		case name == "wifi" && len(args) == 1 && args[0] == "reload":
			return nil, nil
		case name == "ifup" && len(args) == 1 && args[0] == "giwifi_wwan_wan_a":
			return nil, nil
		case joined == "ubus call network.interface.giwifi_wwan_wan_a status":
			return []byte(statusJSON(true, "phy0-sta0", "10.0.0.5", "10.0.0.1")), nil
		default:
			return nil, errors.New("unexpected command: " + joined)
		}
	}
	clk := newFakeClock()
	m := newTestManager(t, dir, fr, readyFunc(func(ctx context.Context, iface, portalURL string) (bool, string) {
		readyIface, readyPortal = iface, portalURL
		return true, ""
	}), clk)
	results, err := m.Apply(context.Background(), "wan_a", "http://portal.test")
	if err != nil {
		t.Fatalf("Apply 失败: %v", err)
	}
	if len(results) != 1 || results[0].Name != "wan_a" || results[0].Network != "giwifi_wwan_wan_a" ||
		results[0].Device != "phy0-sta0" || results[0].IPv4 != "10.0.0.5" || results[0].Gateway != "10.0.0.1" || !results[0].Changed {
		t.Fatalf("ApplyResult 错误: %+v", results)
	}
	if readyIface != "phy0-sta0" || readyPortal != "http://portal.test" {
		t.Fatalf("IfaceReady 参数=(%q,%q)", readyIface, readyPortal)
	}
	calls := fr.snapshot()
	var batch *recordedCall
	var summary []string
	for i := range calls {
		summary = append(summary, callSummary(calls[i]))
		if calls[i].name == "uci" && len(calls[i].args) == 1 && calls[i].args[0] == "batch" {
			batch = &calls[i]
		}
		if joined := strings.Join(calls[i].args, " "); strings.Contains(joined, secret) {
			t.Fatalf("WiFi 密码泄漏到命令行参数: %s", summary[len(summary)-1])
		}
	}
	if batch == nil {
		t.Fatalf("未调用 uci batch: %v", summary)
	}
	for _, needle := range []string{
		"delete wireless.giwifi_sta_old",
		"delete network.giwifi_wwan_old",
		"set wireless.giwifi_sta_wan_a=wifi-iface",
		"set wireless.giwifi_sta_wan_a.key='p'\\''ass 123'",
		"set wireless.giwifi_sta_wan_a.ssid='Campus WiFi'",
		"set network.giwifi_wwan_wan_a=interface",
		"set network.giwifi_wwan_wan_a.proto='dhcp'",
		"commit wireless",
		"commit network",
	} {
		if !strings.Contains(batch.stdin, needle) {
			t.Errorf("batch 缺少 %q；实际:\n%s", needle, batch.stdin)
		}
	}
	if strings.Contains(batch.stdin, "user_ap") || strings.Contains(batch.stdin, "network.lan") {
		t.Fatalf("batch 修改了用户段:\n%s", batch.stdin)
	}
	// 验证 reload 顺序：network reload → wifi reload → ifup → 状态轮询。
	idx := func(want string) int {
		for i, s := range summary {
			if s == want {
				return i
			}
		}
		return -1
	}
	netReload := idx("ubus call network reload")
	wifiReload := idx("wifi reload")
	ifReload := idx("ifup giwifi_wwan_wan_a")
	statusCall := idx("ubus call network.interface.giwifi_wwan_wan_a status")
	if netReload < 0 || wifiReload < 0 || ifReload < 0 || statusCall < 0 || !(netReload < wifiReload && wifiReload < ifReload && ifReload < statusCall) {
		t.Fatalf("reload/轮询顺序错误: %v", summary)
	}

	// 已同步且就绪时再次 Apply 不应再写 UCI 或 reload（幂等、避免中断同 radio 的 AP）。
	freshDir := t.TempDir()
	mustWrite(t, filepath.Join(freshDir, "giwifi-portal"), portalUCI(secret))
	mustWrite(t, filepath.Join(freshDir, "wireless"), syncedWireless())
	mustWrite(t, filepath.Join(freshDir, "network"), syncedNetwork())
	fr2 := &fakeRunner{}
	fr2.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		if joined == "ubus call network.interface.giwifi_wwan_wan_a status" {
			return []byte(statusJSON(true, "phy0-sta0", "10.0.0.5", "10.0.0.1")), nil
		}
		return nil, errors.New("unexpected command: " + joined)
	}
	m2 := newTestManager(t, freshDir, fr2, nil, newFakeClock())
	results, err = m2.Apply(context.Background(), "wan_a", "http://portal.test")
	if err != nil {
		t.Fatalf("幂等 Apply 失败: %v", err)
	}
	if results[0].Changed || results[0].Device != "phy0-sta0" {
		t.Fatalf("幂等 Apply 结果错误: %+v", results)
	}
	for _, c := range fr2.snapshot() {
		if c.name == "uci" || c.name == "wifi" || c.name == "ifup" || c.name == "ifdown" || c.name == "ubus" && len(c.args) > 1 && c.args[1] == "network" {
			t.Fatalf("配置未变化时不应写配置或 reload: %s", callSummary(c))
		}
	}

	// 不存在的 wifi_wan、禁用段与非法段名在写入前即失败。
	if _, err := m2.Apply(context.Background(), "missing", ""); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("不存在 wifi_wan 应报错，得到 %v", err)
	}
	if _, err := m2.Apply(context.Background(), "bad-name", ""); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("非法 wifi_wan 段名应报错，得到 %v", err)
	}
}

// TestApplyRollbackOnBatchError 校验 uci batch 失败时恢复原配置文件、清理未提交增量并重载，且错误文本脱敏。
func TestApplyRollbackOnBatchError(t *testing.T) {
	dir := t.TempDir()
	const secret = "top-secret-key"
	mustWrite(t, filepath.Join(dir, "giwifi-portal"), portalUCI(secret))
	origWireless := syncedWireless()
	origNetwork := syncedNetwork()
	mustWrite(t, filepath.Join(dir, "wireless"), origWireless)
	mustWrite(t, filepath.Join(dir, "network"), origNetwork)
	// 将已有段改成旧配置，确保会触发写配置。
	mustWrite(t, filepath.Join(dir, "wireless"), "config wifi-iface 'giwifi_sta_wan_a'\n\toption device 'radio0'\n\toption ssid 'Old SSID'\n\toption encryption 'none'\n")
	origWireless = readText(t, filepath.Join(dir, "wireless"))
	fr := &fakeRunner{}
	fr.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		switch {
		case name == "uci" && len(args) == 1 && args[0] == "batch":
			// 模拟 uci 已部分写入文件，随后失败；错误文本故意包含密码检查脱敏。
			mustWrite(t, filepath.Join(dir, "wireless"), "corrupted-by-uci-batch\n")
			return nil, errors.New("uci failed with input: " + string(stdin))
		case joined == "uci -q revert wireless" || joined == "uci -q revert network":
			return nil, nil
		case joined == "ubus call network reload" || joined == "wifi reload":
			return nil, nil
		default:
			return nil, errors.New("unexpected command: " + joined)
		}
	}
	m := newTestManager(t, dir, fr, nil, newFakeClock())
	_, err := m.Apply(context.Background(), "wan_a", "http://portal.test")
	if err == nil || !strings.Contains(err.Error(), "failed to write WiFi configuration") {
		t.Fatalf("batch 失败应返回写配置错误，得到 %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("回滚错误文本泄漏密码: %v", err)
	}
	if got := readText(t, filepath.Join(dir, "wireless")); got != origWireless {
		t.Fatalf("回滚后 wireless 内容未被恢复:\n%s", got)
	}
	if got := readText(t, filepath.Join(dir, "network")); got != origNetwork {
		t.Fatalf("回滚后 network 内容未被恢复:\n%s", got)
	}
	var summary []string
	for _, c := range fr.snapshot() {
		summary = append(summary, callSummary(c))
	}
	joined := strings.Join(summary, "\n")
	for _, want := range []string{"uci batch", "uci -q revert wireless", "uci -q revert network", "ubus call network reload", "wifi reload"} {
		if !strings.Contains(joined, want) {
			t.Errorf("回滚流程缺少 %q；实际:\n%s", want, joined)
		}
	}
}

// TestApplyTimeoutRollsBack 校验接口一直未就绪时回滚配置并返回包含原因的英文错误。
func TestApplyTimeoutRollsBack(t *testing.T) {
	dir := t.TempDir()
	const secret = "timeout-secret"
	mustWrite(t, filepath.Join(dir, "giwifi-portal"), portalUCI(secret))
	origWireless := "config wifi-iface 'user_ap'\n\toption device 'radio0'\n"
	origNetwork := "config interface 'lan'\n\toption device 'br-lan'\n"
	mustWrite(t, filepath.Join(dir, "wireless"), origWireless)
	mustWrite(t, filepath.Join(dir, "network"), origNetwork)
	fr := &fakeRunner{}
	fr.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		switch {
		case name == "uci" && len(args) == 1 && args[0] == "batch":
			mustWrite(t, filepath.Join(dir, "wireless"), "new-managed-wifi\n")
			mustWrite(t, filepath.Join(dir, "network"), "new-managed-network\n")
			return nil, nil
		case name == "uci" && len(args) >= 2 && args[0] == "-q" && args[1] == "revert":
			return nil, nil
		case joined == "ubus call network reload" || joined == "wifi reload" || strings.HasPrefix(joined, "ifup "):
			return nil, nil
		case joined == "ubus call network.interface.giwifi_wwan_wan_a status":
			return []byte(`{"interface":"giwifi_wwan_wan_a","up":false}`), nil
		default:
			return nil, errors.New("unexpected command: " + joined)
		}
	}
	clk := newFakeClock()
	m := newTestManager(t, dir, fr, nil, clk)
	_, err := m.Apply(context.Background(), "wan_a", "http://portal.test")
	if err == nil || !strings.Contains(err.Error(), "did not become ready") || !strings.Contains(err.Error(), "not up yet") {
		t.Fatalf("超时应返回未就绪原因，得到 %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("错误文本泄漏密码: %v", err)
	}
	if got := readText(t, filepath.Join(dir, "wireless")); got != origWireless || readText(t, filepath.Join(dir, "network")) != origNetwork {
		t.Fatalf("超时后配置未回滚: wireless=%q network=%q", got, readText(t, filepath.Join(dir, "network")))
	}
	// 虚拟时间应推进到等待超时（3s）。
	if got := clk.Now().Sub(time.Unix(1000, 0)); got != 3*time.Second {
		t.Fatalf("等待时钟推进=%v，期望 3s", got)
	}
}

// TestApplyUnchangedRestartsLogicalWithoutWifiReload 校验配置未变但链路断开时只做 ifdown/ifup 逻辑接口，不触发 wifi reload。
func TestApplyUnchangedRestartsLogicalWithoutWifiReload(t *testing.T) {
	dir := t.TempDir()
	const secret = "p'ass 123"
	mustWrite(t, filepath.Join(dir, "giwifi-portal"), portalUCI(secret))
	mustWrite(t, filepath.Join(dir, "wireless"), syncedWireless())
	mustWrite(t, filepath.Join(dir, "network"), syncedNetwork())
	restarted := false
	fr := &fakeRunner{}
	fr.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		switch {
		case name == "ifup" && len(args) == 1 && args[0] == "giwifi_wwan_wan_a":
			restarted = true
			return nil, nil
		case name == "ifdown" && len(args) == 1 && args[0] == "giwifi_wwan_wan_a":
			return nil, nil
		case joined == "ubus call network.interface.giwifi_wwan_wan_a status":
			if restarted {
				return []byte(statusJSON(true, "phy0-sta0", "10.0.0.9", "10.0.0.1")), nil
			}
			return []byte(`{"interface":"giwifi_wwan_wan_a","up":false}`), nil
		default:
			return nil, errors.New("unexpected command (wifi reload must not be used for unchanged config): " + joined)
		}
	}
	m := newTestManager(t, dir, fr, nil, newFakeClock())
	results, err := m.Apply(context.Background(), "wan_a", "http://portal.test")
	if err != nil {
		t.Fatalf("未变更配置的恢复失败: %v", err)
	}
	if results[0].Changed || results[0].Device != "phy0-sta0" || results[0].IPv4 != "10.0.0.9" {
		t.Fatalf("恢复结果错误: %+v", results)
	}
	var summary []string
	for _, c := range fr.snapshot() {
		summary = append(summary, callSummary(c))
	}
	joined := strings.Join(summary, "\n")
	for _, want := range []string{"ifdown giwifi_wwan_wan_a", "ifup giwifi_wwan_wan_a"} {
		if !strings.Contains(joined, want) {
			t.Errorf("缺少逻辑接口恢复调用 %q: %v", want, summary)
		}
	}
	for _, forbidden := range []string{"uci batch", "wifi reload", "ubus call network reload"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("未变更配置不应调用 %q: %v", forbidden, summary)
		}
	}
}

// TestRemoveAndRecover 校验移除只删除插件段、幂等无残留，Recover 仅使用 ifdown/ifup 逻辑接口。
func TestRemoveAndRecover(t *testing.T) {
	dir := t.TempDir()
	const secret = "remove-secret"
	mustWrite(t, filepath.Join(dir, "giwifi-portal"), portalUCI(secret))
	mustWrite(t, filepath.Join(dir, "wireless"), syncedWireless())
	mustWrite(t, filepath.Join(dir, "network"), syncedNetwork())
	fr := &fakeRunner{}
	fr.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		switch {
		case name == "uci" && len(args) == 1 && args[0] == "batch":
			return nil, nil
		case joined == "ubus call network reload" || joined == "wifi reload":
			return nil, nil
		case name == "ifdown" && len(args) == 1 && args[0] == "giwifi_wwan_wan_a":
			return nil, nil
		case name == "ifup" && len(args) == 1 && args[0] == "giwifi_wwan_wan_a":
			return nil, nil
		default:
			return nil, errors.New("unexpected command: " + joined)
		}
	}
	clk := newFakeClock()
	m := newTestManager(t, dir, fr, nil, clk)
	if err := m.Remove(context.Background(), "wan_a"); err != nil {
		t.Fatalf("Remove 失败: %v", err)
	}
	var batch *recordedCall
	for i := range fr.snapshot() {
		if fr.snapshot()[i].name == "uci" {
			batch = &fr.snapshot()[i]
		}
	}
	if batch == nil {
		t.Fatal("Remove 未调用 uci batch")
	}
	for _, want := range []string{"delete wireless.giwifi_sta_wan_a", "delete network.giwifi_wwan_wan_a", "commit wireless", "commit network"} {
		if !strings.Contains(batch.stdin, want) {
			t.Errorf("Remove batch 缺少 %q:\n%s", want, batch.stdin)
		}
	}
	if strings.Contains(batch.stdin, "user_ap") || strings.Contains(batch.stdin, "network.lan") {
		t.Fatalf("Remove 修改了用户段:\n%s", batch.stdin)
	}

	// 段不存在时 Remove 幂等返回且不触发命令。
	emptyDir := t.TempDir()
	mustWrite(t, filepath.Join(emptyDir, "giwifi-portal"), portalUCI(secret))
	mustWrite(t, filepath.Join(emptyDir, "wireless"), "config wifi-iface 'user_ap'\n\toption device 'radio0'\n")
	mustWrite(t, filepath.Join(emptyDir, "network"), "config interface 'lan'\n\toption proto 'static'\n")
	frEmpty := &fakeRunner{}
	mEmpty := newTestManager(t, emptyDir, frEmpty, nil, newFakeClock())
	if err := mEmpty.Remove(context.Background(), "wan_a"); err != nil {
		t.Fatalf("幂等 Remove 失败: %v", err)
	}
	if len(frEmpty.snapshot()) != 0 {
		t.Fatalf("无托管段时 Remove 不应调用命令: %+v", frEmpty.snapshot())
	}

	// Recover：仅 ifdown/ifup 逻辑接口、不 wifi reload、不触碰 UCI；无密码进入 argv。
	fr2 := &fakeRunner{handler: fr.handler}
	clk2 := newFakeClock()
	m2 := newTestManager(t, dir, fr2, nil, clk2)
	executed, err := m2.Recover(context.Background(), "wan_a")
	if err != nil || !executed {
		t.Fatalf("Recover=(%v,%v)，期望 (true,nil)", executed, err)
	}
	calls := fr2.snapshot()
	if len(calls) != 2 || callSummary(calls[0]) != "ifdown giwifi_wwan_wan_a" || callSummary(calls[1]) != "ifup giwifi_wwan_wan_a" {
		t.Fatalf("Recover 调用序列错误: %+v", calls)
	}
	if got := clk2.Now().Sub(time.Unix(1000, 0)); got != time.Second {
		t.Fatalf("Recover 等待时间=%v，期望 1s", got)
	}
	if _, err := m2.Recover(context.Background(), "missing"); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("未知上联 Recover 应报错，得到 %v", err)
	}
	if _, err := m2.Recover(context.Background(), "bad-name"); err == nil {
		t.Fatal("非法段名 Recover 应报错")
	}
}

// TestApplyCleansStaleManagedSectionsWhenAllDisabled 校验全部 wifi_wan 被禁用时，
// 无参数 Apply 会清理遗留的插件自有 wireless/network 段并重载；若本就无残留则报配置错误。
func TestApplyCleansStaleManagedSectionsWhenAllDisabled(t *testing.T) {
	dir := t.TempDir()
	const secret = "stale-secret"
	disabled := strings.Join([]string{
		"config wifi_wan 'wan_a'",
		"\toption enabled '0'",
		"\toption radio 'radio0'",
		"\toption ssid 'Campus WiFi'",
		"\toption encryption 'psk2'",
		"\toption key '" + secret + "'",
		"",
	}, "\n")
	mustWrite(t, filepath.Join(dir, "giwifi-portal"), disabled)
	mustWrite(t, filepath.Join(dir, "wireless"), syncedWireless())
	mustWrite(t, filepath.Join(dir, "network"), syncedNetwork())
	fr := &fakeRunner{}
	fr.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		switch {
		case name == "uci" && len(args) == 1 && args[0] == "batch":
			return nil, nil
		case joined == "ubus call network reload" || joined == "wifi reload":
			return nil, nil
		default:
			return nil, errors.New("unexpected command: " + joined)
		}
	}
	m := newTestManager(t, dir, fr, nil, newFakeClock())
	results, err := m.Apply(context.Background(), "", "http://portal.test")
	if err != nil {
		t.Fatalf("清理遗留段失败: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("全部禁用时不应返回就绪结果: %+v", results)
	}
	var batch *recordedCall
	var summary []string
	calls := fr.snapshot()
	for i := range calls {
		c := calls[i]
		summary = append(summary, callSummary(c))
		if c.name == "uci" && len(c.args) == 1 && c.args[0] == "batch" {
			batch = &calls[i]
		}
	}
	if batch == nil {
		t.Fatalf("清理遗留段应调用 uci batch: %v", summary)
	}
	for _, want := range []string{"delete wireless.giwifi_sta_wan_a", "delete network.giwifi_wwan_wan_a", "commit wireless", "commit network"} {
		if !strings.Contains(batch.stdin, want) {
			t.Errorf("清理 batch 缺少 %q:\n%s", want, batch.stdin)
		}
	}
	for _, forbidden := range []string{"user_ap", "network.lan", secret} {
		if strings.Contains(batch.stdin, forbidden) {
			t.Errorf("清理 batch 不应包含 %q:\n%s", forbidden, batch.stdin)
		}
	}

	// 全部禁用且没有遗留插件段时保持原有错误，避免 CLI 静默成功。
	cleanDir := t.TempDir()
	mustWrite(t, filepath.Join(cleanDir, "giwifi-portal"), disabled)
	mustWrite(t, filepath.Join(cleanDir, "wireless"), "config wifi-iface 'user_ap'\n\toption device 'radio0'\n")
	mustWrite(t, filepath.Join(cleanDir, "network"), "config interface 'lan'\n\toption proto 'static'\n")
	frClean := &fakeRunner{handler: func(name string, args []string, stdin []byte) ([]byte, error) {
		return nil, errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	}}
	mClean := newTestManager(t, cleanDir, frClean, nil, newFakeClock())
	if _, err := mClean.Apply(context.Background(), "", "http://portal.test"); err == nil || !strings.Contains(err.Error(), "no enabled wifi_wan sections configured") {
		t.Fatalf("无启用项且无残留应返回配置错误，得到 %v", err)
	}
	if len(frClean.snapshot()) != 0 {
		t.Fatalf("无启用项且无残留不应调用命令: %+v", frClean.snapshot())
	}
}
