package wifimanage

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
)

// UplinkStatus 是单个 wifi_wan 段的配置与运行时状态投影（绝不含密码）。
type UplinkStatus struct {
	Name          string `json:"name"`
	Enabled       bool   `json:"enabled"`
	Radio         string `json:"radio"`
	SSID          string `json:"ssid"`
	BSSID         string `json:"bssid,omitempty"`
	Encryption    string `json:"encryption"`
	Network       string `json:"network"`
	State         string `json:"state"`
	Reason        string `json:"reason,omitempty"`
	Up            bool   `json:"up"`
	Associated    bool   `json:"associated"`
	Device        string `json:"l3_device,omitempty"`
	IPv4          string `json:"ipv4,omitempty"`
	Gateway       string `json:"gateway,omitempty"`
	Signal        int    `json:"signal,omitempty"`
	Quality       int    `json:"quality,omitempty"`
	QualityMax    int    `json:"quality_max,omitempty"`
	ESSID         string `json:"essid,omitempty"`
	Account       string `json:"account,omitempty"`
	AccountOnline *bool  `json:"account_online"`
}

// Report 是 wifi status 的完整输出；Warnings 来自配置加载，不包含密钥。
type Report struct {
	Radios   []RadioStatus  `json:"radios"`
	Uplinks  []UplinkStatus `json:"uplinks"`
	Warnings []string       `json:"warnings,omitempty"`
}

// netifdStatus 是 ubus call network.interface.<name> status 的受限投影。
type netifdStatus struct {
	Interface string `json:"interface"`
	Up        bool   `json:"up"`
	Pending   bool   `json:"pending"`
	Device    string `json:"device"`
	L3Device  string `json:"l3_device"`
	IPv4      []struct {
		Address string          `json:"address"`
		Mask    json.RawMessage `json:"mask"`
	} `json:"ipv4-address"`
	Route []struct {
		Target  json.RawMessage `json:"target"`
		Mask    json.RawMessage `json:"mask"`
		Nexthop json.RawMessage `json:"nexthop"`
	} `json:"route"`
}

// rawScalar 把 JSON 字符串或数字归一化为字符串；缺失/非法返回空串。
func rawScalar(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return ""
		}
		return s
	}
	if _, err := strconv.ParseFloat(trimmed, 64); err == nil {
		return trimmed
	}
	return ""
}

// firstIPv4 返回 netifd 报告的接口首个 IPv4 地址。
func (s netifdStatus) firstIPv4() string {
	for _, addr := range s.IPv4 {
		if addr.Address != "" {
			return addr.Address
		}
	}
	return ""
}

// defaultGateway 返回 netifd 报告的默认路由下一跳（无则空串）。
func (s netifdStatus) defaultGateway() string {
	for _, r := range s.Route {
		target := rawScalar(r.Target)
		mask := rawScalar(r.Mask)
		nexthop := rawScalar(r.Nexthop)
		if (target == "0.0.0.0" || target == "0") && (mask == "0" || mask == "") && nexthop != "" {
			return nexthop
		}
	}
	return ""
}

// interfaceStatus 调用 ubus 查询 netifd 逻辑接口状态；接口不存在或命令失败返回 error。
func (m *Manager) interfaceStatus(ctx context.Context, netName string) (netifdStatus, error) {
	if !networkPattern.MatchString(netName) {
		return netifdStatus{}, fmt.Errorf("invalid network interface name %q", netName)
	}
	out, err := m.run(ctx, ubusTimeout, nil, "ubus", "call", "network.interface."+netName, "status")
	if err != nil {
		return netifdStatus{}, redact(err)
	}
	var st netifdStatus
	if err := json.Unmarshal(out, &st); err != nil {
		return netifdStatus{}, fmt.Errorf("failed to parse status of network interface %s: %w", netName, err)
	}
	if st.Interface == "" {
		st.Interface = netName
	}
	return st, nil
}

// linkInfo 是从 iwinfo 查询到的关联/信号信息（不可用时为零值）。
type linkInfo struct {
	Mode       string
	ESSID      string
	Signal     int
	Quality    int
	QualityMax int
}

// linkInfo 查询 STA 网卡的无线信息：优先 ubus iwinfo JSON，失败时回退 iwinfo CLI 文本。
func (m *Manager) linkInfo(ctx context.Context, device string) linkInfo {
	if !config.ValidIfaceName(device) {
		return linkInfo{}
	}
	arg, _ := json.Marshal(map[string]string{"device": device})
	out, err := m.run(ctx, ubusTimeout, nil, "ubus", "call", "iwinfo", "info", string(arg))
	if err == nil {
		var raw struct {
			Mode       string `json:"mode"`
			ESSID      string `json:"essid"`
			SSID       string `json:"ssid"`
			Signal     int    `json:"signal"`
			Quality    int    `json:"quality"`
			QualityMax int    `json:"quality_max"`
		}
		if json.Unmarshal(out, &raw) == nil && (raw.Mode != "" || raw.ESSID != "" || raw.SSID != "" || raw.Signal != 0 || raw.Quality != 0) {
			essid := raw.ESSID
			if essid == "" {
				essid = raw.SSID
			}
			return linkInfo{Mode: raw.Mode, ESSID: strings.ToValidUTF8(essid, "\uFFFD"), Signal: raw.Signal, Quality: raw.Quality, QualityMax: raw.QualityMax}
		}
	}
	out, err = m.run(ctx, ubusTimeout, nil, "iwinfo", device, "info")
	if err != nil {
		return linkInfo{}
	}
	return parseIwinfoInfo(string(out))
}

// 以下正则解析 iwinfo <device> info 的文本输出。
var (
	iwinfoInfoESSIDPattern   = regexp.MustCompile("(?i)ESSID:\\s*(.*)$")
	iwinfoInfoModePattern    = regexp.MustCompile("(?i)Mode:\\s*([^\\s]+)")
	iwinfoInfoSignalPattern  = regexp.MustCompile("(?i)Signal:\\s*(-?[0-9]+)\\s*dBm")
	iwinfoInfoQualityPattern = regexp.MustCompile("(?i)Quality:\\s*([0-9]+)/([0-9]+)")
)

// parseIwinfoInfo 解析 iwinfo 文本输出中的关联/信号字段。
func parseIwinfoInfo(text string) linkInfo {
	var info linkInfo
	for _, line := range strings.Split(text, "\n") {
		if m := iwinfoInfoModePattern.FindStringSubmatch(line); m != nil && info.Mode == "" {
			info.Mode = m[1]
		}
		if m := iwinfoInfoESSIDPattern.FindStringSubmatch(line); m != nil {
			essid := strings.TrimSpace(m[1])
			if len(essid) >= 2 && essid[0] == '"' && essid[len(essid)-1] == '"' {
				essid = essid[1 : len(essid)-1]
			}
			info.ESSID = strings.ToValidUTF8(essid, "\uFFFD")
		}
		if m := iwinfoInfoSignalPattern.FindStringSubmatch(line); m != nil {
			fmt.Sscanf(m[1], "%d", &info.Signal)
		}
		if m := iwinfoInfoQualityPattern.FindStringSubmatch(line); m != nil {
			fmt.Sscanf(m[1], "%d", &info.Quality)
			fmt.Sscanf(m[2], "%d", &info.QualityMax)
		}
	}
	return info
}

// Resolve 返回 wifi_wan 当前对应的 Linux l3_device 网卡名；不可用时返回
// (空串, 英文原因)。该函数不修改配置，供 daemon/CLI 在每个检查周期解析账号出接口。
func (m *Manager) Resolve(ctx context.Context, wanName string) (string, string) {
	if err := validateNameArg(wanName); err != nil {
		return "", err.Error()
	}
	wans, _ := config.LoadWifiWANsReport(m.uciPath)
	w, ok := findWAN(wans, wanName)
	if !ok {
		return "", fmt.Sprintf("WiFi uplink %s is not configured", wanName)
	}
	if !w.Enabled {
		return "", fmt.Sprintf("WiFi uplink %s is disabled", wanName)
	}
	if err := validateWAN(w); err != nil {
		return "", fmt.Sprintf("WiFi uplink %s has invalid configuration: %s", wanName, err)
	}
	netName := w.EffectiveNetwork()
	st, err := m.interfaceStatus(ctx, netName)
	if err != nil {
		return "", fmt.Sprintf("WiFi uplink %s is not ready: network interface %s is unavailable", wanName, netName)
	}
	if !st.Up {
		return "", fmt.Sprintf("WiFi uplink %s is not connected yet (network interface %s is down)", wanName, netName)
	}
	dev := st.L3Device
	if !config.ValidIfaceName(dev) {
		return "", fmt.Sprintf("WiFi uplink %s has no usable L3 device yet", wanName)
	}
	return dev, ""
}

// Status 合并 wifi_wan 配置、netifd 接口状态与 iwinfo 关联/信号信息。
// 单个 uplink 的运行时查询失败只影响该条目的 state/reason，不影响其余条目输出。
func (m *Manager) Status(ctx context.Context) Report {
	report := Report{Radios: make([]RadioStatus, 0), Uplinks: make([]UplinkStatus, 0)}
	if radios, err := m.Radios(ctx); err == nil {
		report.Radios = radios
	}
	wans, warnings := config.LoadWifiWANsReport(m.uciPath)
	report.Warnings = warnings
	accounts, _ := config.LoadAccountsReport(m.uciPath)
	accountByWAN := make(map[string]string)
	for _, a := range accounts {
		if a.WifiWAN != "" {
			if _, exists := accountByWAN[a.WifiWAN]; !exists {
				accountByWAN[a.WifiWAN] = a.Name
			}
		}
	}
	for _, w := range wans {
		st := UplinkStatus{
			Name:       w.Name,
			Enabled:    w.Enabled,
			Radio:      w.Radio,
			SSID:       w.SSID,
			BSSID:      w.BSSID,
			Encryption: w.Encryption,
			Network:    w.EffectiveNetwork(),
			Account:    accountByWAN[w.Name],
		}
		if !w.Enabled {
			st.State = "disabled"
			report.Uplinks = append(report.Uplinks, st)
			continue
		}
		ns, err := m.interfaceStatus(ctx, st.Network)
		if err != nil {
			st.State = "down"
			st.Reason = fmt.Sprintf("network interface %s is unavailable", st.Network)
			report.Uplinks = append(report.Uplinks, st)
			continue
		}
		st.Up = ns.Up
		if config.ValidIfaceName(ns.L3Device) {
			st.Device = ns.L3Device
		}
		st.IPv4 = ns.firstIPv4()
		st.Gateway = ns.defaultGateway()
		st.Associated = st.Up && st.Device != ""
		if st.Device != "" {
			info := m.linkInfo(ctx, st.Device)
			st.Signal = info.Signal
			st.Quality = info.Quality
			st.QualityMax = info.QualityMax
			if info.ESSID != "" {
				st.ESSID = info.ESSID
			}
		}
		switch {
		case !st.Up || st.Device == "":
			st.State = "down"
			st.Associated = false
		case st.IPv4 == "":
			st.State = "no_ipv4"
		case st.Gateway == "":
			st.State = "no_gateway"
		default:
			st.State = "ready"
		}
		report.Uplinks = append(report.Uplinks, st)
	}
	return report
}
