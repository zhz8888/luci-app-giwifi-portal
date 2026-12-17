// Package portal 实现 GiWiFi Web Portal 认证的纯协议函数：
// 登录页表单解析、encodeURIComponent 等价编码、AES-128-CBC ZeroPadding、
// 认证响应解析与自动换绑判定，以及轻量会话缓存。
//
// 本包只依赖 Go 标准库，不进行任何网络或文件 IO，便于离线单元测试。
package portal

import (
	"errors"
	"strings"
	"time"
)

// WebAESKey 是 Web Portal 表单加密使用的固定 AES-128 密钥，与参考实现 Python
// 版 giwifi-portal 中的 WEB_AES_KEY 保持逐字节一致。
var WebAESKey = []byte("1234567887654321")

// LoginPath 是获取登录页与会话隐藏字段的相对路径（拼在 base_url 之后）。
const LoginPath = "/gportal/web/login?has_reload=1&pagetype=login&logintype=1"

// DefaultSessionMaxAge 是会话隐藏字段（sign/userIp）的默认缓存时长。
const DefaultSessionMaxAge time.Duration = 60 * time.Second

// MaxPageBytes 是 HTML 解析允许的最大登录页字节数（8 MiB）。超过上限时
// ParseLoginForm/ParseLoginFieldsChecked 返回 ErrPageTooLarge，
// ParseLoginFields 返回空 map，避免恶意超大页面导致无界内存分配。
const MaxPageBytes = 8 << 20

// MaxInputs 是单次 HTML 解析最多收集的 <input> 数量，用于约束恶意页面。
const MaxInputs = 10000

// 预定义的终端 UA 完整字符串（与参考实现 UA_PRESETS 一致）。
const (
	// uaIPad 是 iPad 终端预设 User-Agent。
	uaIPad = "Mozilla/5.0 (iPad; CPU OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1"
	// uaIPhone 是 iPhone 终端预设 User-Agent。
	uaIPhone = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1"
	// uaWindows 是 Windows 桌面终端预设 User-Agent。
	uaWindows = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"
	// uaAndroid 是 Android 终端预设 User-Agent。
	uaAndroid = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Mobile Safari/537.36"
)

// UAPresets 是 device_type 到完整 User-Agent 的预设映射，包含
// windows、ipad、iphone、android 四项。
var UAPresets = map[string]string{
	"windows": uaWindows,
	"ipad":    uaIPad,
	"iphone":  uaIPhone,
	"android": uaAndroid,
}

// UserAgent 选择请求使用的 User-Agent：自定义 deviceUA 非空时优先；
// 否则按小写 deviceType 查预设；未知类型回退 windows。
func UserAgent(deviceType, deviceUA string) string {
	if deviceUA != "" {
		return deviceUA
	}
	if ua, ok := UAPresets[strings.ToLower(deviceType)]; ok {
		return ua
	}
	return uaWindows
}

// 预定义的已命名错误，调用方可用 errors.Is 判定。
var (
	// ErrInvalidKeyLength 表示 AES-128 key 长度不是 16 字节。
	ErrInvalidKeyLength = errors.New("portal: AES-128 key must be 16 bytes")
	// ErrInvalidIVLength 表示 IV 长度不是 16 字节。
	ErrInvalidIVLength = errors.New("portal: IV must be 16 bytes")
	// ErrPageTooLarge 表示登录页超过 MaxPageBytes。
	ErrPageTooLarge = errors.New("portal: login page exceeds 8 MiB limit")
	// ErrTooManyInputs 表示表单中 <input> 数量超过 MaxInputs。
	ErrTooManyInputs = errors.New("portal: too many input elements")
	// ErrFormNotFound 表示页面中找不到指定 id 的登录表单。
	ErrFormNotFound = errors.New("portal: login form not found")
	// ErrInvalidFormIV 表示表单中的 iv 隐藏字段缺失或长度不是 16 字节。
	ErrInvalidFormIV = errors.New("portal: login form iv must be 16 bytes")
	// ErrInvalidAuthResponse 表示认证返回不是合法 JSON 对象。
	ErrInvalidAuthResponse = errors.New("portal: invalid auth response")
)
