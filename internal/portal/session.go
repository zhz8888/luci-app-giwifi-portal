package portal

import "time"

// Session 是每个账号的轻量会话缓存：保存 PHPSESSID 与最近解析的
// (sign, userIp) 隐藏字段，在线轮询时避免每次全量抓登录页。
// 零值不可用：MaxAge 为 0 时 NeedsRefresh 永远为 true，请用
// Session{MaxAge: DefaultSessionMaxAge} 初始化。
type Session struct {
	SID       string
	Sign      string
	UserIP    string
	FetchedAt time.Time
	MaxAge    time.Duration
}

// NeedsRefresh 判断是否必须重新抓取登录页：
// sign 或 user_ip 为空、MaxAge 非正、或距 FetchedAt 已超过 MaxAge 时返回 true。
func (s Session) NeedsRefresh(now time.Time) bool {
	if s.Sign == "" || s.UserIP == "" {
		return true
	}
	if s.MaxAge <= 0 {
		return true
	}
	return now.Sub(s.FetchedAt) >= s.MaxAge
}

// Update 记录一次成功抓取的结果。新 sid 为空时保留原有 SID（与参考实现
// self.sid = sid or self.sid 一致），Sign/UserIP/FetchedAt 一律覆盖。
func (s *Session) Update(sid, sign, userIP string, now time.Time) {
	if sid != "" {
		s.SID = sid
	}
	s.Sign = sign
	s.UserIP = userIP
	s.FetchedAt = now
}
