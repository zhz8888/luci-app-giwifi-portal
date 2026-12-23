package wifimanage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
)

// ApplyResult 描述一个 wifi_wan 应用后的实际就绪接口。
type ApplyResult struct {
	Name    string `json:"name"`
	Network string `json:"network"`
	Device  string `json:"l3_device"`
	IPv4    string `json:"ipv4,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	Changed bool   `json:"changed"`
}

// fileSnapshot 保存 UCI 配置文件修改前的原始内容，用于失败回滚。
type fileSnapshot struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode
}

// snapshotFile 读取文件原始字节与权限；文件不存在时记录 existed=false。
func snapshotFile(path string) (fileSnapshot, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fileSnapshot{path: path}, nil
		}
		return fileSnapshot{}, fmt.Errorf("failed to inspect %s: %w", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fileSnapshot{}, fmt.Errorf("failed to read %s: %w", path, err)
	}
	return fileSnapshot{path: path, existed: true, data: data, mode: info.Mode().Perm()}, nil
}

// restore 将快照原子写回原路径；原文件本不存在时删除新建文件。
func (s fileSnapshot) restore() error {
	if !s.existed {
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("failed to remove %s during rollback: %w", s.path, err)
		}
		return nil
	}
	mode := s.mode
	if mode == 0 {
		mode = 0o600
	}
	tmp := s.path + ".giwifi-rollback"
	if err := os.WriteFile(tmp, s.data, mode); err != nil {
		return fmt.Errorf("failed to stage rollback of %s: %w", s.path, err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("failed to restore %s during rollback: %w", s.path, err)
	}
	return nil
}

// loadConfigFile 读取 UCI 配置；文件不存在视为空配置，其他读取/解析错误原样返回。
func loadConfigFile(path string) (*config.Config, error) {
	cfg, err := config.LoadUCI(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	return cfg, nil
}

// managedSections 从解析后的配置中收集指定类型与段名前缀的插件既有段及其选项副本。
func managedSections(cfg *config.Config, secType, prefix string) map[string]map[string]string {
	out := make(map[string]map[string]string)
	if cfg == nil {
		return out
	}
	for name, sec := range cfg.Sections {
		if sec == nil || sec.Type != secType || !strings.HasPrefix(name, prefix) {
			continue
		}
		opts := make(map[string]string, len(sec.Options))
		for k, v := range sec.Options {
			opts[k] = v
		}
		out[name] = opts
	}
	return out
}

// sameOptions 判断两组 UCI 选项是否完全一致。
func sameOptions(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// desiredSections 把启用的 wifi_wan 投影为插件自有 wireless/network 段的期望选项。
func desiredSections(wans []config.WifiWAN) (wireless, network map[string]map[string]string, enabled []config.WifiWAN, err error) {
	wireless = make(map[string]map[string]string)
	network = make(map[string]map[string]string)
	for _, w := range wans {
		if !w.Enabled {
			continue
		}
		if err := validateWAN(w); err != nil {
			return nil, nil, nil, err
		}
		sta := staSectionName(w)
		netName := w.EffectiveNetwork()
		if _, exists := wireless[sta]; exists {
			return nil, nil, nil, fmt.Errorf("duplicate wireless section %s", sta)
		}
		if _, exists := network[netName]; exists {
			return nil, nil, nil, fmt.Errorf("network interface %s is used by multiple wifi_wan sections", netName)
		}
		opts := map[string]string{
			"device":     w.Radio,
			"network":    netName,
			"mode":       "sta",
			"ssid":       w.SSID,
			"encryption": w.Encryption,
			"disabled":   "0",
		}
		if w.Encryption != "none" {
			opts["key"] = w.Key
		}
		if w.BSSID != "" {
			opts["bssid"] = w.BSSID
		}
		wireless[sta] = opts
		network[netName] = map[string]string{"proto": "dhcp"}
		enabled = append(enabled, w)
	}
	return wireless, network, enabled, nil
}

// planBatch 计算幂等的 uci batch 脚本；返回的脚本已排除密码以外的所有日志痕迹。
func planBatch(existingW, existingN, desiredW, desiredN map[string]map[string]string) (lines []string, wirelessChanged, networkChanged bool) {
	wNames := sortedKeys(existingW)
	for _, name := range wNames {
		// 纵深防御：即使调用方误把用户段放进 existing 映射，也只删除本插件保留前缀的段。
		if !strings.HasPrefix(name, "giwifi_sta_") {
			continue
		}
		if _, keep := desiredW[name]; !keep {
			lines = append(lines, "delete wireless."+name)
			wirelessChanged = true
		}
	}
	nNames := sortedKeys(existingN)
	for _, name := range nNames {
		if !strings.HasPrefix(name, "giwifi_wwan") {
			continue
		}
		if _, keep := desiredN[name]; !keep {
			lines = append(lines, "delete network."+name)
			networkChanged = true
		}
	}
	for _, name := range sortedKeys(desiredW) {
		opts := desiredW[name]
		if cur, ok := existingW[name]; ok && sameOptions(cur, opts) {
			continue
		}
		if _, ok := existingW[name]; ok {
			lines = append(lines, "delete wireless."+name)
		}
		lines = append(lines, "set wireless."+name+"=wifi-iface")
		for _, key := range sortedKeys(opts) {
			lines = append(lines, fmt.Sprintf("set wireless.%s.%s=%s", name, key, uciQuote(opts[key])))
		}
		wirelessChanged = true
	}
	for _, name := range sortedKeys(desiredN) {
		opts := desiredN[name]
		if cur, ok := existingN[name]; ok && sameOptions(cur, opts) {
			continue
		}
		if _, ok := existingN[name]; ok {
			lines = append(lines, "delete network."+name)
		}
		lines = append(lines, "set network."+name+"=interface")
		for _, key := range sortedKeys(opts) {
			lines = append(lines, fmt.Sprintf("set network.%s.%s=%s", name, key, uciQuote(opts[key])))
		}
		networkChanged = true
	}
	if wirelessChanged {
		lines = append(lines, "commit wireless")
	}
	if networkChanged {
		lines = append(lines, "commit network")
	}
	return lines, wirelessChanged, networkChanged
}

// sortedKeys 返回 map 的有序键列表，保证 uci batch 与状态输出稳定。
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// wanSecrets 收集配置中的 WiFi 密码用于错误脱敏。
func wanSecrets(wans []config.WifiWAN) []string {
	secrets := make([]string, 0, len(wans))
	for _, w := range wans {
		if w.Key != "" {
			secrets = append(secrets, w.Key)
		}
	}
	return secrets
}

// rollback 恢复配置文件并清理 UCI 未提交增量，随后尽力重载回原配置。
func (m *Manager) rollback(ctx context.Context, snaps []fileSnapshot) error {
	var errs []string
	for _, s := range snaps {
		if err := s.restore(); err != nil {
			errs = append(errs, err.Error())
		}
	}
	_, _ = m.run(ctx, uciTimeout, nil, "uci", "-q", "revert", "wireless")
	_, _ = m.run(ctx, uciTimeout, nil, "uci", "-q", "revert", "network")
	_, _ = m.run(ctx, reloadTimeout, nil, "ubus", "call", "network", "reload")
	_, _ = m.run(ctx, reloadTimeout, nil, "wifi", "reload")
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// reloadUCI 重新加载 network 与 wireless 配置并触发目标逻辑接口启动；ifup 失败留给就绪轮询判定。
func (m *Manager) reloadUCI(ctx context.Context, targets []config.WifiWAN) error {
	if _, err := m.run(ctx, reloadTimeout, nil, "ubus", "call", "network", "reload"); err != nil {
		return redact(fmt.Errorf("failed to reload network configuration: %w", err))
	}
	if _, err := m.run(ctx, reloadTimeout, nil, "wifi", "reload"); err != nil {
		return redact(fmt.Errorf("failed to reload wireless configuration: %w", err))
	}
	for _, t := range targets {
		_, _ = m.run(ctx, ifupTimeout, nil, "ifup", t.EffectiveNetwork())
	}
	return nil
}

// Apply 将启用的 wifi_wan 配置幂等写入插件自有 wireless/network UCI 段，必要时重载无线与网络，
// 然后轮询确认 l3_device、IPv4 与既有 IfaceReady 均就绪。
// name 非空时只等待该上联；name 为空时应用并等待全部启用上联。
// 配置写入、重载或等待失败都会回滚到调用前的 UCI 文件并重载恢复。
func (m *Manager) Apply(ctx context.Context, name, portalURL string) (results []ApplyResult, err error) {
	if name != "" {
		if err := validateNameArg(name); err != nil {
			return nil, err
		}
	}
	err = m.withOpLock(func() error {
		wans, _ := config.LoadWifiWANsReport(m.uciPath)
		targetNames := make(map[string]bool)
		if name != "" {
			w, ok := findWAN(wans, name)
			if !ok {
				return fmt.Errorf("wifi_wan %s is not configured", name)
			}
			if !w.Enabled {
				return fmt.Errorf("wifi_wan %s is disabled", name)
			}
			targetNames[name] = true
		}
		desiredW, desiredN, enabled, err := desiredSections(wans)
		if err != nil {
			return err
		}
		targets := make([]config.WifiWAN, 0, len(enabled))
		for _, w := range enabled {
			if name == "" || targetNames[w.Name] {
				targets = append(targets, w)
			}
		}
		secrets := wanSecrets(wans)

		cfgW, err := loadConfigFile(m.wirelessPath)
		if err != nil {
			return err
		}
		cfgN, err := loadConfigFile(m.networkPath)
		if err != nil {
			return err
		}
		existingW := managedSections(cfgW, "wifi-iface", "giwifi_sta_")
		existingN := managedSections(cfgN, "interface", "giwifi_wwan")
		lines, wirelessChanged, networkChanged := planBatch(existingW, existingN, desiredW, desiredN)
		changed := wirelessChanged || networkChanged
		// 没有任何启用的 wifi_wan 时仍允许清理遗留的插件自有段；若本就无残留则报错保持既有 CLI 语义。
		if len(targets) == 0 && !changed {
			return fmt.Errorf("no enabled wifi_wan sections configured")
		}

		results = make([]ApplyResult, len(targets))
		for i, t := range targets {
			results[i] = ApplyResult{Name: t.Name, Network: t.EffectiveNetwork(), Changed: changed}
		}

		var snaps []fileSnapshot
		if changed {
			snapW, err := snapshotFile(m.wirelessPath)
			if err != nil {
				return redact(err, secrets...)
			}
			snapN, err := snapshotFile(m.networkPath)
			if err != nil {
				return redact(err, secrets...)
			}
			snaps = []fileSnapshot{snapW, snapN}
			script := strings.Join(lines, "\n") + "\n"
			if _, err := m.run(ctx, uciTimeout, []byte(script), "uci", "batch"); err != nil {
				upstream := redact(err, secrets...)
				rbErr := m.rollback(context.WithoutCancel(ctx), snaps)
				if rbErr != nil {
					return fmt.Errorf("%w (rollback failed: %v)", upstream, rbErr)
				}
				return redact(fmt.Errorf("failed to write WiFi configuration: %w", upstream), secrets...)
			}
			if err := m.reloadUCI(ctx, targets); err != nil {
				upstream := redact(err, secrets...)
				rbErr := m.rollback(context.WithoutCancel(ctx), snaps)
				if rbErr != nil {
					return fmt.Errorf("%w (rollback failed: %v)", upstream, rbErr)
				}
				return redact(fmt.Errorf("WiFi configuration reload failed: %w", upstream), secrets...)
			}
		}

		// 先立即检查；配置未变化但当前链路未就绪时，只做 netifd 逻辑接口 ifdown/ifup，不触发 wifi reload。
		pending := make([]int, 0, len(targets))
		var lastReason string
		for i, t := range targets {
			ready, reason := m.checkTarget(ctx, t, portalURL, &results[i])
			if ready {
				continue
			}
			pending = append(pending, i)
			lastReason = reason
		}
		if len(pending) > 0 && !changed {
			for _, i := range pending {
				t := targets[i]
				if err := m.restartLogical(ctx, t.EffectiveNetwork()); err != nil {
					lastReason = err.Error()
				}
			}
		}

		deadline := m.now().Add(m.waitTimeout)
		for len(pending) > 0 {
			next := pending[:0]
			for _, i := range pending {
				ready, reason := m.checkTarget(ctx, targets[i], portalURL, &results[i])
				if ready {
					continue
				}
				lastReason = reason
				next = append(next, i)
			}
			pending = next
			if len(pending) == 0 {
				break
			}
			if !m.now().Before(deadline) {
				upstream := redact(fmt.Errorf("WiFi uplink %s did not become ready: %s", targets[pending[0]].Name, lastReason), secrets...)
				if changed {
					if rbErr := m.rollback(context.WithoutCancel(ctx), snaps); rbErr != nil {
						return fmt.Errorf("%w (rollback failed: %v)", upstream, rbErr)
					}
				}
				return upstream
			}
			if err := m.sleep(ctx, m.pollInterval); err != nil {
				upstream := redact(fmt.Errorf("WiFi uplink %s readiness check canceled: %w", targets[pending[0]].Name, err), secrets...)
				if changed {
					rbErr := m.rollback(context.WithoutCancel(ctx), snaps)
					if rbErr != nil {
						return fmt.Errorf("%w (rollback failed: %v)", upstream, rbErr)
					}
				}
				return upstream
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// checkTarget 查询单个目标上联的 netifd 状态并运行既有 IfaceReady；就绪时填充 result。
func (m *Manager) checkTarget(ctx context.Context, w config.WifiWAN, portalURL string, result *ApplyResult) (bool, string) {
	netName := w.EffectiveNetwork()
	st, err := m.interfaceStatus(ctx, netName)
	if err != nil {
		return false, fmt.Sprintf("network interface %s is unavailable", netName)
	}
	if !st.Up {
		return false, fmt.Sprintf("network interface %s is not up yet", netName)
	}
	dev := st.L3Device
	if !config.ValidIfaceName(dev) {
		return false, fmt.Sprintf("network interface %s has no L3 device yet (association may have failed)", netName)
	}
	ipv4 := st.firstIPv4()
	if ipv4 == "" {
		return false, fmt.Sprintf("interface %s has no IPv4 address yet (DHCP not completed or association failed)", dev)
	}
	if m.readiness != nil {
		ready, why := m.readiness.IfaceReady(ctx, dev, portalURL)
		if !ready {
			return false, why
		}
	}
	result.Device = dev
	result.IPv4 = ipv4
	result.Gateway = st.defaultGateway()
	return true, ""
}

// restartLogical 仅对 netifd 逻辑接口执行 ifdown → 等待 → ifup，不重载无线配置，避免中断同 radio 的 AP 客户端。
func (m *Manager) restartLogical(ctx context.Context, netName string) error {
	if _, err := m.run(ctx, ifupTimeout, nil, "ifdown", netName); err != nil {
		// down 失败不代表接口仍为 up；无条件尽力 ifup，并保留错误供调用方判定。
		upErr := m.tryIfup(ctx, netName)
		if upErr != nil {
			return redact(fmt.Errorf("failed to restart network interface %s: ifdown: %v; ifup: %w", netName, err, upErr))
		}
		return redact(fmt.Errorf("failed to bring network interface %s down: %w", netName, err))
	}
	if err := m.sleep(ctx, time.Second); err != nil {
		return err
	}
	if err := m.tryIfup(ctx, netName); err != nil {
		return redact(fmt.Errorf("failed to bring network interface %s up: %w", netName, err))
	}
	return nil
}

// tryIfup 调用 ifup 并返回错误。
func (m *Manager) tryIfup(ctx context.Context, netName string) error {
	_, err := m.run(ctx, ifupTimeout, nil, "ifup", netName)
	return redact(err)
}

// Remove 删除指定 wifi_wan 生成的插件自有 wireless/network UCI 段并重载；失败时回滚。
// 它不删除 giwifi-portal 中的 wifi_wan 段，便于清理后重新连接。
func (m *Manager) Remove(ctx context.Context, name string) error {
	if err := validateNameArg(name); err != nil {
		return err
	}
	return m.withOpLock(func() error {
		wans, _ := config.LoadWifiWANsReport(m.uciPath)
		w, ok := findWAN(wans, name)
		if !ok {
			// 允许清理已从 giwifi-portal 删除但遗留默认命名段的场景。
			w = config.WifiWAN{Name: name}
		}
		sta := staSectionName(w)
		netName := w.EffectiveNetwork()
		secrets := wanSecrets(wans)
		cfgW, err := loadConfigFile(m.wirelessPath)
		if err != nil {
			return redact(err, secrets...)
		}
		cfgN, err := loadConfigFile(m.networkPath)
		if err != nil {
			return redact(err, secrets...)
		}
		existingW := managedSections(cfgW, "wifi-iface", "giwifi_sta_")
		existingN := managedSections(cfgN, "interface", "giwifi_wwan")
		lines := make([]string, 0)
		_, hasW := existingW[sta]
		_, hasN := existingN[netName]
		if hasW {
			lines = append(lines, "delete wireless."+sta)
		}
		if hasN {
			lines = append(lines, "delete network."+netName)
		}
		if len(lines) == 0 {
			return nil
		}
		if hasW {
			lines = append(lines, "commit wireless")
		}
		if hasN {
			lines = append(lines, "commit network")
		}
		snapW, err := snapshotFile(m.wirelessPath)
		if err != nil {
			return redact(err, secrets...)
		}
		snapN, err := snapshotFile(m.networkPath)
		if err != nil {
			return redact(err, secrets...)
		}
		snaps := []fileSnapshot{snapW, snapN}
		script := strings.Join(lines, "\n") + "\n"
		if _, err := m.run(ctx, uciTimeout, []byte(script), "uci", "batch"); err != nil {
			upstream := redact(err, secrets...)
			rbErr := m.rollback(context.WithoutCancel(ctx), snaps)
			if rbErr != nil {
				return fmt.Errorf("%w (rollback failed: %v)", upstream, rbErr)
			}
			return fmt.Errorf("failed to remove WiFi configuration: %w", upstream)
		}
		if err := m.reloadUCI(ctx, nil); err != nil {
			upstream := redact(err, secrets...)
			rbErr := m.rollback(context.WithoutCancel(ctx), snaps)
			if rbErr != nil {
				return fmt.Errorf("%w (rollback failed: %v)", upstream, rbErr)
			}
			return upstream
		}
		return nil
	})
}

// Recover 通过 netifd 逻辑接口 ifdown/ifup 重启 wifi_wan 的 STA 接口（用于运行期关联或 DHCP 故障恢复）。
// 它不调用 wifi reload，避免中断同 radio 上的 AP 客户端；返回 executed=false 表示已有恢复在进行。
func (m *Manager) Recover(ctx context.Context, name string) (executed bool, err error) {
	if err := validateNameArg(name); err != nil {
		return false, err
	}
	if !m.recoverMu.TryLock() {
		return false, nil
	}
	defer m.recoverMu.Unlock()
	wans, _ := config.LoadWifiWANsReport(m.uciPath)
	w, ok := findWAN(wans, name)
	if !ok {
		return false, fmt.Errorf("wifi_wan %s is not configured", name)
	}
	if !w.Enabled {
		return false, fmt.Errorf("wifi_wan %s is disabled", name)
	}
	netName := w.EffectiveNetwork()
	downErr := m.runIfdown(ctx, netName)
	sleepErr := m.sleep(ctx, time.Second)
	upErr := m.tryIfup(ctx, netName)
	if downErr != nil && upErr != nil {
		return true, redact(fmt.Errorf("failed to recover network interface %s: ifdown: %v; ifup: %w", netName, downErr, upErr))
	}
	if upErr != nil {
		return true, redact(fmt.Errorf("failed to recover network interface %s: ifup: %w", netName, upErr))
	}
	if sleepErr != nil {
		return true, sleepErr
	}
	if downErr != nil {
		return true, redact(fmt.Errorf("failed to recover network interface %s: ifdown: %w", netName, downErr))
	}
	return true, nil
}

// runIfdown 执行 ifdown 并返回错误。
func (m *Manager) runIfdown(ctx context.Context, netName string) error {
	_, err := m.run(ctx, ifupTimeout, nil, "ifdown", netName)
	return redact(err)
}
