package wifimanage

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// RadioStatus 描述一个无线射频（wifi-device）的运行时配置与启用状态。
type RadioStatus struct {
	Radio    string   `json:"radio"`
	Up       bool     `json:"up"`
	Disabled bool     `json:"disabled"`
	Band     string   `json:"band,omitempty"`
	Channel  string   `json:"channel,omitempty"`
	Ifnames  []string `json:"-"`
}

// ScanResult 描述扫描到的一个 BSS（同一 SSID 的不同 BSSID 分别列出）。
type ScanResult struct {
	Radio             string `json:"radio"`
	SSID              string `json:"ssid"`
	BSSID             string `json:"bssid"`
	Channel           int    `json:"channel"`
	Signal            int    `json:"signal"`
	Quality           int    `json:"quality,omitempty"`
	QualityMax        int    `json:"quality_max,omitempty"`
	Encryption        string `json:"encryption"`
	EncryptionEnabled bool   `json:"encryption_enabled"`
	Hidden            bool   `json:"hidden,omitempty"`
}

// wirelessRadioJSON 是 ubus call network.wireless status 的受限投影。
type wirelessRadioJSON struct {
	Up       bool `json:"up"`
	Disabled bool `json:"disabled"`
	Config   struct {
		Band    string          `json:"band"`
		Hwmode  string          `json:"hwmode"`
		Channel json.RawMessage `json:"channel"`
	} `json:"config"`
	Interfaces []struct {
		Ifname string `json:"ifname"`
	} `json:"interfaces"`
}

// Radios 查询当前无线射频列表；ubus 不可用或输出非法时返回英文错误。
func (m *Manager) Radios(ctx context.Context) ([]RadioStatus, error) {
	out, err := m.run(ctx, ubusTimeout, nil, "ubus", "call", "network.wireless", "status")
	if err != nil {
		return nil, redact(fmt.Errorf("failed to query wireless radios: %w", err))
	}
	raw := make(map[string]wirelessRadioJSON)
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse wireless status: %w", err)
	}
	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)
	radios := make([]RadioStatus, 0, len(names))
	for _, name := range names {
		r := raw[name]
		band := r.Config.Band
		if band == "" {
			band = r.Config.Hwmode
		}
		rs := RadioStatus{
			Radio:    name,
			Up:       r.Up,
			Disabled: r.Disabled,
			Band:     band,
			Channel:  rawScalar(r.Config.Channel),
		}
		for _, iface := range r.Interfaces {
			if iface.Ifname != "" {
				rs.Ifnames = append(rs.Ifnames, iface.Ifname)
			}
		}
		radios = append(radios, rs)
	}
	return radios, nil
}

// rawScanResultJSON 是 ubus iwinfo scan 单个结果的受限投影。
type rawScanResultJSON struct {
	SSID       string `json:"ssid"`
	BSSID      string `json:"bssid"`
	Channel    int    `json:"channel"`
	Signal     int    `json:"signal"`
	Quality    int    `json:"quality"`
	QualityMax int    `json:"quality_max"`
	Encryption struct {
		Enabled     bool   `json:"enabled"`
		Description string `json:"description"`
	} `json:"encryption"`
}

// Scan 扫描指定 radio（空串表示扫描全部 radio）并返回按信号强度降序排列的 SSID 列表。
// 先尝试 ubus iwinfo JSON 接口（与 LuCI 无线页面一致），失败时回退到 iwinfo CLI 文本输出；
// 缺少无线扫描能力时返回明确英文错误，不静默伪装成空结果。
func (m *Manager) Scan(ctx context.Context, radio string) ([]ScanResult, error) {
	if radio != "" && !radioPattern.MatchString(radio) {
		return nil, fmt.Errorf("invalid radio name %q", radio)
	}
	radios, radioErr := m.Radios(ctx)
	targets := make([]string, 0, 1)
	if radio == "" {
		if radioErr != nil {
			return nil, radioErr
		}
		if len(radios) == 0 {
			return nil, fmt.Errorf("no wireless radios found")
		}
		for _, r := range radios {
			targets = append(targets, r.Radio)
		}
	} else {
		targets = append(targets, radio)
	}
	all := make([]ScanResult, 0)
	for _, target := range targets {
		candidates := []string{target}
		if radioErr == nil {
			for _, r := range radios {
				if r.Radio != target {
					continue
				}
				for _, name := range r.Ifnames {
					if name != target {
						candidates = append(candidates, name)
					}
				}
				break
			}
		}
		results, err := m.scanOne(ctx, target, candidates)
		if err != nil {
			return nil, err
		}
		all = append(all, results...)
	}
	sortScanResults(all)
	return all, nil
}

// scanOne 对单个 radio 依次尝试可用候选设备名（UCI 段名与已有接口 netdev）的 JSON/CLI 扫描。
func (m *Manager) scanOne(ctx context.Context, radio string, candidates []string) ([]ScanResult, error) {
	var lastErr error
	for _, dev := range candidates {
		arg, _ := json.Marshal(map[string]string{"device": dev})
		out, err := m.run(ctx, scanTimeout, nil, "ubus", "call", "iwinfo", "scan", string(arg))
		if err == nil {
			var payload struct {
				Results []rawScanResultJSON `json:"results"`
			}
			if jsonErr := json.Unmarshal(out, &payload); jsonErr == nil {
				results := make([]ScanResult, 0, len(payload.Results))
				for _, raw := range payload.Results {
					results = append(results, convertRawScan(radio, raw))
				}
				sortScanResults(results)
				return results, nil
			} else {
				lastErr = fmt.Errorf("failed to parse iwinfo scan response: %w", jsonErr)
			}
		} else {
			lastErr = err
		}
		out, err = m.run(ctx, scanTimeout, nil, "iwinfo", dev, "scan")
		if err == nil {
			text := strings.TrimSpace(string(out))
			if text == "" {
				return []ScanResult{}, nil
			}
			results := parseIwinfoScan(text)
			if len(results) > 0 {
				for i := range results {
					results[i].Radio = radio
				}
				sortScanResults(results)
				return results, nil
			}
			lastErr = fmt.Errorf("iwinfo returned no recognizable scan entries")
			continue
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no scan candidate device available")
	}
	return nil, redact(fmt.Errorf("WiFi scan failed on radio %s: %w", radio, lastErr))
}

// convertRawScan 把 ubus iwinfo JSON 条目转换为插件统一的扫描结果。
func convertRawScan(radio string, raw rawScanResultJSON) ScanResult {
	enc := "none"
	enabled := raw.Encryption.Enabled
	if enabled && raw.Encryption.Description != "" {
		enc = raw.Encryption.Description
	}
	return ScanResult{
		Radio:             radio,
		SSID:              strings.ToValidUTF8(raw.SSID, "\uFFFD"),
		BSSID:             strings.ToLower(raw.BSSID),
		Channel:           raw.Channel,
		Signal:            raw.Signal,
		Quality:           raw.Quality,
		QualityMax:        raw.QualityMax,
		Encryption:        enc,
		EncryptionEnabled: enabled,
		Hidden:            raw.SSID == "",
	}
}

// 以下正则解析 iwinfo CLI scan 文本（不同版本字段顺序略有差异）。
var (
	iwinfoCellPattern       = regexp.MustCompile(`(?i)^\s*Cell\s+\d+\s*-\s*Address:\s*([0-9a-f:]{17})`)
	iwinfoESSIDPattern      = regexp.MustCompile(`(?i)ESSID:\s*(.*)$`)
	iwinfoChannelPattern    = regexp.MustCompile(`(?i)Channel:\s*([0-9]+)`)
	iwinfoSignalPattern     = regexp.MustCompile(`(?i)Signal:\s*(-?[0-9]+)\s*dBm`)
	iwinfoQualityPattern    = regexp.MustCompile(`(?i)Quality:\s*([0-9]+)/([0-9]+)`)
	iwinfoEncryptionPattern = regexp.MustCompile(`(?i)Encryption:\s*(.*)$`)
)

// parseIwinfoScan 解析 iwinfo <device> scan 的文本输出；无法识别的行忽略。
func parseIwinfoScan(text string) []ScanResult {
	results := make([]ScanResult, 0)
	var current *ScanResult
	flush := func() {
		if current != nil {
			if current.SSID == "" {
				current.Hidden = true
			}
			if current.Encryption == "" {
				current.Encryption = "none"
			} else if strings.EqualFold(strings.TrimSpace(current.Encryption), "none") {
				current.Encryption = "none"
			} else {
				current.EncryptionEnabled = true
			}
			results = append(results, *current)
			current = nil
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if m := iwinfoCellPattern.FindStringSubmatch(line); m != nil {
			flush()
			current = &ScanResult{BSSID: strings.ToLower(m[1])}
			continue
		}
		if current == nil {
			continue
		}
		if m := iwinfoESSIDPattern.FindStringSubmatch(line); m != nil {
			essid := strings.TrimSpace(m[1])
			if len(essid) >= 2 && essid[0] == '"' && essid[len(essid)-1] == '"' {
				essid = essid[1 : len(essid)-1]
			}
			current.SSID = strings.ToValidUTF8(essid, "\uFFFD")
		}
		if m := iwinfoChannelPattern.FindStringSubmatch(line); m != nil {
			fmt.Sscanf(m[1], "%d", &current.Channel)
		}
		if m := iwinfoSignalPattern.FindStringSubmatch(line); m != nil {
			fmt.Sscanf(m[1], "%d", &current.Signal)
		}
		if m := iwinfoQualityPattern.FindStringSubmatch(line); m != nil {
			fmt.Sscanf(m[1], "%d", &current.Quality)
			fmt.Sscanf(m[2], "%d", &current.QualityMax)
		}
		if m := iwinfoEncryptionPattern.FindStringSubmatch(line); m != nil {
			current.Encryption = strings.TrimSpace(m[1])
		}
	}
	flush()
	return results
}

// sortScanResults 按信号强度降序、SSID/BSSID 升序排列扫描结果。
func sortScanResults(results []ScanResult) {
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].Signal != results[j].Signal {
			return results[i].Signal > results[j].Signal
		}
		if results[i].SSID != results[j].SSID {
			return results[i].SSID < results[j].SSID
		}
		return results[i].BSSID < results[j].BSSID
	})
}
