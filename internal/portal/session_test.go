package portal

import (
	"testing"
	"time"
)

// TestSessionNeedsRefreshZeroValue 验证会话需要刷新零值相关行为。
func TestSessionNeedsRefreshZeroValue(t *testing.T) {
	var s Session
	if !s.NeedsRefresh(time.Unix(0, 0)) {
		t.Fatalf("zero Session must need refresh")
	}
}

// TestSessionNeedsRefreshMatrix 验证会话需要刷新矩阵相关行为。
func TestSessionNeedsRefreshMatrix(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cases := []struct {
		name string
		sess Session
		want bool
	}{
		{
			name: "fresh",
			sess: Session{Sign: "s", UserIP: "1.2.3.4", FetchedAt: now.Add(-10 * time.Second), MaxAge: time.Minute},
			want: false,
		},
		{
			name: "expired",
			sess: Session{Sign: "s", UserIP: "1.2.3.4", FetchedAt: now.Add(-61 * time.Second), MaxAge: time.Minute},
			want: true,
		},
		{
			name: "exactly_max_age",
			sess: Session{Sign: "s", UserIP: "1.2.3.4", FetchedAt: now.Add(-time.Minute), MaxAge: time.Minute},
			want: true,
		},
		{
			name: "missing_sign",
			sess: Session{UserIP: "1.2.3.4", FetchedAt: now, MaxAge: time.Minute},
			want: true,
		},
		{
			name: "missing_user_ip",
			sess: Session{Sign: "s", FetchedAt: now, MaxAge: time.Minute},
			want: true,
		},
		{
			name: "non_positive_max_age",
			sess: Session{Sign: "s", UserIP: "1.2.3.4", FetchedAt: now, MaxAge: 0},
			want: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.sess.NeedsRefresh(now); got != c.want {
				t.Fatalf("NeedsRefresh() = %v, want %v", got, c.want)
			}
		})
	}
}

// TestSessionUpdate 验证会话更新相关行为。
func TestSessionUpdate(t *testing.T) {
	now := time.Unix(1700000000, 0)
	s := Session{MaxAge: DefaultSessionMaxAge}
	s.Update("sid-1", "sign-1", "10.0.0.2", now)
	if s.SID != "sid-1" || s.Sign != "sign-1" || s.UserIP != "10.0.0.2" || !s.FetchedAt.Equal(now) {
		t.Fatalf("Update did not set fields: %+v", s)
	}
	if s.NeedsRefresh(now) {
		t.Fatalf("session must be fresh right after Update")
	}
	// 新 sid 为空时保留原 SID（与参考实现 self.sid = sid or self.sid 一致）。
	later := now.Add(30 * time.Second)
	s.Update("", "sign-2", "10.0.0.3", later)
	if s.SID != "sid-1" {
		t.Fatalf("SID must be preserved when new sid is empty, got %q", s.SID)
	}
	if s.Sign != "sign-2" || s.UserIP != "10.0.0.3" || !s.FetchedAt.Equal(later) {
		t.Fatalf("Update must overwrite sign/userIP/fetchedAt: %+v", s)
	}
	if s.NeedsRefresh(later) {
		t.Fatalf("session must be fresh right after the second Update")
	}
	if !s.NeedsRefresh(later.Add(DefaultSessionMaxAge)) {
		t.Fatalf("session must need refresh after MaxAge")
	}
}

// TestDefaultSessionMaxAge 验证默认会话最大时长相关行为。
func TestDefaultSessionMaxAge(t *testing.T) {
	if DefaultSessionMaxAge != 60*time.Second {
		t.Fatalf("DefaultSessionMaxAge = %v, want 60s (参考实现 max_age=60)", DefaultSessionMaxAge)
	}
}
