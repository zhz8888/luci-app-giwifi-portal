// Package daemon 实现 GiWiFi 认证业务、CLI 与常驻守护逻辑。
package daemon

import (
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
)

// accountPollState 描述一次在线检查的三种结果，对应参考实现中 online 的 True/False/None。
type accountPollState int

const (
	// onlineUnknown 表示在线状态未知（网络或协议异常），对应 Python 的 online=None。
	onlineUnknown accountPollState = iota // 网络/协议异常，对应 Python 的 online is None
	// onlineFalse 表示明确查询到账号离线。
	onlineFalse
	// onlineTrue 表示明确查询到账号在线。
	onlineTrue
)

const (
	// minPollInterval 是轮询间隔下限（秒）。
	minPollInterval = 10
	// initialBackoff 是首次出现故障时的退避起始秒数。
	initialBackoff = 30
	// maxBackoff 是普通退避的封顶秒数。
	maxBackoff = 300
	// longBackoffRate 是风控类失败的退避秒数。
	longBackoffRate = 900
	// longBackoffQuota 是配额用尽类失败的退避秒数。
	longBackoffQuota = 1800
)

// EffectiveInterval 返回轮询间隔钳位后的值（10 秒至 24 小时）。
func EffectiveInterval(interval int) int {
	if interval < minPollInterval {
		return minPollInterval
	}
	if interval > config.MaxPollInterval {
		return config.MaxPollInterval
	}
	return interval
}

// NextBackoff 实现指数退避：30 → 60 → 120 → 240 → 300（封顶）。
func NextBackoff(cur int) int {
	if cur <= 0 {
		return initialBackoff
	}
	if cur >= maxBackoff {
		return maxBackoff
	}
	next := cur * 2
	if next > maxBackoff {
		return maxBackoff
	}
	return next
}

// LongBackoffSeconds 返回 Portal 限时/风控类失败的长退避秒数；0 表示不适用。
// info 既可能是 Portal 原始中文提示，也可能是本程序生成的英文兜底提示，两类关键词都要识别。
func LongBackoffSeconds(info string) int {
	lower := strings.ToLower(info)
	if strings.Contains(info, "热点") || strings.Contains(info, "共享") || strings.Contains(info, "15分钟") ||
		strings.Contains(lower, "hotspot") || strings.Contains(lower, "tethering") || strings.Contains(lower, "risk control") {
		return longBackoffRate
	}
	if strings.Contains(info, "时长已用完") || strings.Contains(info, "时长用完") {
		return longBackoffQuota
	}
	return 0
}

// JitterSeconds 返回正常轮询的随机抖动秒数：0..max(1, interval/5)，包含两端。
func JitterSeconds(interval int, randIntn func(int) int) int {
	interval = EffectiveInterval(interval)
	max := interval / 5
	if max < 1 {
		max = 1
	}
	if randIntn == nil {
		randIntn = rand.Intn
	}
	return randIntn(max + 1)
}

// PollDelay 返回正常轮询周期：interval + 0..20% 抖动。
func PollDelay(interval int, randIntn func(int) int) time.Duration {
	interval = EffectiveInterval(interval)
	return time.Duration(interval+JitterSeconds(interval, randIntn)) * time.Second
}

// ParseHHMM 解析界面选择的本地时间 HH:MM；非法值返回 ok=false。
func ParseHHMM(value string) (hour, minute int, ok bool) {
	parts := strings.SplitN(strings.TrimSpace(value), ":", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	hh, errH := strconv.Atoi(strings.TrimSpace(parts[0]))
	mm, errM := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errH != nil || errM != nil {
		return 0, 0, false
	}
	if hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, 0, false
	}
	return hh, mm, true
}

// dailyKey 对应参考实现的 (year, yday, hour, min)，用于同一分钟只触发一次。
type dailyKey struct {
	year, yday int
	hour, min  int
}

// keyFor 把当前时间投影为按分钟去重的 dailyKey。
func keyFor(now time.Time) dailyKey {
	return dailyKey{year: now.Year(), yday: now.YearDay(), hour: now.Hour(), min: now.Minute()}
}

// dailyTrigger 是单个每日任务的去重状态，零值可直接使用。
type dailyTrigger struct {
	last    dailyKey
	hasLast bool
}

// due 判断当前时间是否到达配置的 HH:MM，且本分钟尚未触发过。
// 只有真正到点时才记录 last；禁用或非法时间不会污染状态。
func (d *dailyTrigger) due(now time.Time, enabled bool, hhmm string) bool {
	if !enabled {
		return false
	}
	hh, mm, ok := ParseHHMM(hhmm)
	if !ok {
		return false
	}
	if now.Hour() != hh || now.Minute() != mm {
		return false
	}
	k := keyFor(now)
	if d.hasLast && d.last == k {
		return false
	}
	d.last = k
	d.hasLast = true
	return true
}

// pollDecision 是一次检查/登录失败后的退避与等待结果。
type pollDecision struct {
	backoff   int
	delay     time.Duration
	longLimit bool
}

// decideAfterCheck 按在线检查结果决定是否重置/推进退避与基础延迟。
// onlineFalse 尚未尝试登录，基础延迟仍为正常轮询周期；登录结果由
// decideAfterLoginFailure/decideAfterLoginSuccess 更新。
func decideAfterCheck(online accountPollState, curBackoff, interval int, randIntn func(int) int) pollDecision {
	normal := PollDelay(interval, randIntn)
	switch online {
	case onlineTrue:
		return pollDecision{backoff: 0, delay: normal}
	case onlineFalse:
		return pollDecision{backoff: curBackoff, delay: normal}
	default:
		next := NextBackoff(curBackoff)
		return pollDecision{backoff: next, delay: time.Duration(next) * time.Second}
	}
}

// decideAfterLoginFailure 在登录失败时应用长退避或指数退避。
func decideAfterLoginFailure(curBackoff int, info string) pollDecision {
	if lb := LongBackoffSeconds(info); lb > 0 {
		return pollDecision{backoff: lb, delay: time.Duration(lb) * time.Second, longLimit: true}
	}
	next := NextBackoff(curBackoff)
	return pollDecision{backoff: next, delay: time.Duration(next) * time.Second}
}

// decideAfterLoginSuccess 在登录成功时重置退避，并保持本轮正常轮询周期。
func decideAfterLoginSuccess(interval int, randIntn func(int) int) pollDecision {
	return pollDecision{backoff: 0, delay: PollDelay(interval, randIntn)}
}

// waitDuration 扣除本轮认证耗时，保留至少 1 秒；与参考实现的
// max(1, delay - elapsed) 一致。
func waitDuration(delay, elapsed time.Duration) time.Duration {
	remain := delay - elapsed
	if remain < time.Second {
		return time.Second
	}
	return remain
}
