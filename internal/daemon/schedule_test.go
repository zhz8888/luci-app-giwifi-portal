package daemon

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/portal"
)

// TestNextBackoff 验证下次退避相关行为。
func TestNextBackoff(t *testing.T) {
	cases := []struct{ in, want int }{
		{0, 30}, {-5, 30}, {1, 2}, {15, 30}, {30, 60}, {60, 120}, {120, 240}, {240, 300}, {300, 300}, {900, 300},
	}
	for _, c := range cases {
		if got := NextBackoff(c.in); got != c.want {
			t.Errorf("NextBackoff(%d)=%d want %d", c.in, got, c.want)
		}
	}
}

// TestLongBackoffSeconds 验证长退避秒数相关行为。
func TestLongBackoffSeconds(t *testing.T) {
	cases := []struct {
		info string
		want int
	}{
		{"登录失败（reasoncode=55：热点/共享行为风控，需等待后重试）", 900},
		{"共享行为限制", 900},
		{"请等待15分钟后再试", 900},
		{"今天时长已用完", 1800},
		{"时长用完", 1800},
		{"登录失败 resultCode=2", 0},
		{"", 0},
	}
	for _, c := range cases {
		if got := LongBackoffSeconds(c.info); got != c.want {
			t.Errorf("LongBackoffSeconds(%q)=%d want %d", c.info, got, c.want)
		}
	}
}

// TestLongBackoffForTranslatedReasonMeaning 验证 reasoncode=55 的英文兜底提示仍触发长退避。
func TestLongBackoffForTranslatedReasonMeaning(t *testing.T) {
	resp := portal.AuthResponse{RC: 2, HasRC: true, ReasonCode: 55, HasReasonCode: true}
	info := resp.FailureMessage()
	if got := LongBackoffSeconds(info); got != longBackoffRate {
		t.Fatalf("LongBackoffSeconds(%q) = %d，期望 %d", info, got, longBackoffRate)
	}
	dec := decideAfterLoginFailure(0, info)
	if dec.backoff != longBackoffRate || dec.delay != time.Duration(longBackoffRate)*time.Second || !dec.longLimit {
		t.Fatalf("decideAfterLoginFailure(0, %q) = %+v，期望触发长退避", info, dec)
	}
}

// TestJitterAndPollDelay 验证随机间隔与轮询延迟相关行为。
func TestJitterAndPollDelay(t *testing.T) {
	var gotMax int
	jitter := JitterSeconds(10, func(n int) int { gotMax = n; return n - 1 })
	if gotMax != 3 || jitter != 2 {
		t.Fatalf("JitterSeconds(10) n=%d jitter=%d, want n=3 jitter=2", gotMax, jitter)
	}
	jitter = JitterSeconds(30, func(n int) int { gotMax = n; return 0 })
	if gotMax != 7 || jitter != 0 {
		t.Fatalf("JitterSeconds(30) n=%d jitter=%d, want n=7 jitter=0", gotMax, jitter)
	}
	jitter = JitterSeconds(5, func(n int) int { gotMax = n; return 0 })
	if gotMax != 3 {
		t.Fatalf("JitterSeconds(5) must clamp interval to 10, n=%d", gotMax)
	}
	if d := PollDelay(30, func(int) int { return 6 }); d != 36*time.Second {
		t.Fatalf("PollDelay(30,6)=%v want 36s", d)
	}
	if d := PollDelay(30, func(int) int { return 0 }); d != 30*time.Second {
		t.Fatalf("PollDelay(30,0)=%v want 30s", d)
	}
	if d := PollDelay(30, nil); d < 30*time.Second || d > 36*time.Second {
		t.Fatalf("PollDelay(30,nil)=%v out of range", d)
	}
	if strconv.IntSize == 64 {
		big, err := strconv.Atoi("9223372037")
		if err != nil {
			t.Fatal(err)
		}
		if got := EffectiveInterval(big); got != 86400 {
			t.Fatalf("超大 interval 应钳位到 86400，得到 %d", got)
		}
		if d := PollDelay(big, func(int) int { return 0 }); d != 86400*time.Second {
			t.Fatalf("超大 interval PollDelay=%v", d)
		}
	}
}

// TestWaitForTriggerRequeuesToken 验证等待期间收到的重登令牌不会因 channel 接收而丢失。
func TestWaitForTriggerRequeuesToken(t *testing.T) {
	ch := make(chan struct{}, 1)
	ch <- struct{}{}
	hit, stopped := waitForTrigger(context.Background(), ch, time.Hour)
	if !hit || stopped {
		t.Fatalf("hit=%v stopped=%v，期望 true,false", hit, stopped)
	}
	select {
	case <-ch:
	default:
		t.Fatal("waitForTrigger 不应消费掉待处理的触发令牌")
	}
}

// TestParseHHMM 验证解析时:分 时间相关行为。
func TestParseHHMM(t *testing.T) {
	valid := map[string][2]int{
		"04:00":   {4, 0},
		"4:5":     {4, 5},
		" 23:59 ": {23, 59},
		"0:0":     {0, 0},
	}
	for s, want := range valid {
		h, m, ok := ParseHHMM(s)
		if !ok || h != want[0] || m != want[1] {
			t.Errorf("ParseHHMM(%q)=(%d,%d,%v) want %v", s, h, m, ok, want)
		}
	}
	for _, s := range []string{"", "24:00", "12:60", "-1:00", "abc", "12", "12:3:4", "12:"} {
		if _, _, ok := ParseHHMM(s); ok {
			t.Errorf("ParseHHMM(%q) should be invalid", s)
		}
	}
}

// TestDailyTriggerOncePerDay 验证每日触发器一次每天相关行为。
func TestDailyTriggerOncePerDay(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	t0 := time.Date(2026, 12, 17, 4, 30, 0, 0, loc)
	var d dailyTrigger
	if !d.due(t0, true, "04:30") {
		t.Fatal("first due at 04:30 should trigger")
	}
	if d.due(t0.Add(40*time.Second), true, "04:30") {
		t.Fatal("same minute must trigger only once")
	}
	if d.due(t0.Add(time.Minute), true, "04:30") {
		t.Fatal("04:31 must not trigger")
	}
	// 次日 04:30 应再次触发。
	nextDay := time.Date(2026, 12, 18, 4, 30, 0, 0, loc)
	if !d.due(nextDay, true, "04:30") {
		t.Fatal("next day 04:30 should trigger again")
	}
	if d.due(time.Date(2026, 12, 19, 4, 30, 0, 0, loc), false, "04:30") {
		t.Fatal("disabled trigger must not fire")
	}
	if d.due(time.Date(2026, 12, 19, 4, 30, 0, 0, loc), true, "bad") {
		t.Fatal("invalid time must not fire")
	}
}

// TestDecideAfterCheckAndLogin 验证判定之后检查与登录相关行为。
func TestDecideAfterCheckAndLogin(t *testing.T) {
	zero := func(int) int { return 0 }
	dec := decideAfterCheck(onlineTrue, 240, 30, zero)
	if dec.backoff != 0 || dec.delay != 30*time.Second {
		t.Fatalf("online reset: %+v", dec)
	}
	dec = decideAfterCheck(onlineFalse, 60, 30, func(int) int { return 6 })
	if dec.backoff != 60 || dec.delay != 36*time.Second {
		t.Fatalf("offline before login: %+v", dec)
	}
	dec = decideAfterCheck(onlineUnknown, 0, 30, zero)
	if dec.backoff != 30 || dec.delay != 30*time.Second {
		t.Fatalf("unknown first: %+v", dec)
	}
	dec = decideAfterCheck(onlineUnknown, 60, 30, zero)
	if dec.backoff != 120 || dec.delay != 120*time.Second {
		t.Fatalf("unknown 60: %+v", dec)
	}
	dec = decideAfterLoginFailure(0, "登录失败 resultCode=2")
	if dec.backoff != 30 || dec.delay != 30*time.Second || dec.longLimit {
		t.Fatalf("normal failure: %+v", dec)
	}
	dec = decideAfterLoginFailure(240, "x")
	if dec.backoff != 300 || dec.delay != 300*time.Second {
		t.Fatalf("cap failure: %+v", dec)
	}
	dec = decideAfterLoginFailure(240, "热点/共享行为风控")
	if dec.backoff != 900 || dec.delay != 900*time.Second || !dec.longLimit {
		t.Fatalf("rate limit failure: %+v", dec)
	}
	dec = decideAfterLoginFailure(30, "今天时长已用完")
	if dec.backoff != 1800 || dec.delay != 1800*time.Second || !dec.longLimit {
		t.Fatalf("quota failure: %+v", dec)
	}
	dec = decideAfterLoginSuccess(30, zero)
	if dec.backoff != 0 || dec.delay != 30*time.Second {
		t.Fatalf("login success: %+v", dec)
	}
}

// TestWaitDurationDeductsElapsed 验证等待时长扣除已过时间相关行为。
func TestWaitDurationDeductsElapsed(t *testing.T) {
	cases := []struct{ delay, elapsed, want time.Duration }{
		{30 * time.Second, 10 * time.Second, 20 * time.Second},
		{30 * time.Second, 30 * time.Second, time.Second},
		{30 * time.Second, 40 * time.Second, time.Second},
		{0, 0, time.Second},
	}
	for _, c := range cases {
		if got := waitDuration(c.delay, c.elapsed); got != c.want {
			t.Errorf("waitDuration(%v,%v)=%v want %v", c.delay, c.elapsed, got, c.want)
		}
	}
}
