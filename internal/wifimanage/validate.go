package wifimanage

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
)

// 以下正则校验 wifi_wan 输入；所有值在写入 uci 前先通过校验，避免选项/段落注入。
var (
	radioPattern   = regexp.MustCompile("^[A-Za-z0-9_]+$")
	networkPattern = regexp.MustCompile("^giwifi_wwan[A-Za-z0-9_]*$")
	bssidPattern   = regexp.MustCompile("(?i)^[0-9a-f]{2}(:[0-9a-f]{2}){5}$")
)

// validateWAN 校验 wifi_wan 段字段；返回的英文错误可用于 CLI/LuCI 展示。
func validateWAN(w config.WifiWAN) error {
	if !config.ValidWifiWANSectionName(w.Name) {
		return fmt.Errorf("invalid wifi_wan section name %q", w.Name)
	}
	if !radioPattern.MatchString(w.Radio) {
		return fmt.Errorf("wifi_wan %s: invalid radio name %q", w.Name, w.Radio)
	}
	if w.SSID == "" {
		return fmt.Errorf("wifi_wan %s: SSID is required", w.Name)
	}
	if !utf8.ValidString(w.SSID) || len(w.SSID) > 32 {
		return fmt.Errorf("wifi_wan %s: SSID must be valid UTF-8 and at most 32 bytes", w.Name)
	}
	if hasControlChars(w.SSID) {
		return fmt.Errorf("wifi_wan %s: SSID must not contain control characters", w.Name)
	}
	switch w.Encryption {
	case "none":
		if w.Key != "" {
			return fmt.Errorf("wifi_wan %s: key must be empty when encryption is none", w.Name)
		}
	case "psk2", "sae", "sae-mixed":
		if len(w.Key) < 8 || len(w.Key) > 63 {
			return fmt.Errorf("wifi_wan %s: WPA passphrase must be 8 to 63 characters", w.Name)
		}
		if hasControlChars(w.Key) {
			return fmt.Errorf("wifi_wan %s: key must not contain control characters", w.Name)
		}
	default:
		return fmt.Errorf("wifi_wan %s: unsupported encryption %q (supported: none, psk2, sae, sae-mixed)", w.Name, w.Encryption)
	}
	if w.BSSID != "" && !bssidPattern.MatchString(w.BSSID) {
		return fmt.Errorf("wifi_wan %s: invalid BSSID %q", w.Name, w.BSSID)
	}
	network := w.EffectiveNetwork()
	if len(network) > 64 || !networkPattern.MatchString(network) {
		return fmt.Errorf("wifi_wan %s: network must match giwifi_wwan[A-Za-z0-9_]* and be at most 64 characters", w.Name)
	}
	return nil
}

// hasControlChars 判断字符串是否包含 ASCII 控制字符（含换行、制表符与 NUL）。
func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// uciQuote 把任意值编码为 uci batch 单引号字面量：单引号写成 '\”，其余字符原样保留。
func uciQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// staSectionName 返回 wifi_wan 对应的插件既有 wifi-iface 段名。
func staSectionName(w config.WifiWAN) string {
	return "giwifi_sta_" + w.Name
}
