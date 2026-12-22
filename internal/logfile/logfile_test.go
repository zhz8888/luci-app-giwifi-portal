package logfile

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// fixedNow 返回注入用固定时钟：北京时间 2026-12-17 20:30:00。
func fixedNow() time.Time {
	return time.Date(2026, 12, 17, 12, 30, 0, 0, time.UTC)
}

// newTempLogger 在 t.TempDir() 下构造使用固定时钟的日志写入器。
func newTempLogger(t *testing.T) *Logger {
	t.Helper()
	l := New(filepath.Join(t.TempDir(), "giwifi-portal.log"))
	l.Now = fixedNow
	return l
}

// mustLines 读取日志文件全部行，读取失败则直接终止测试。
func mustLines(t *testing.T, path string) []string {
	t.Helper()
	lines, err := readLines(path)
	if err != nil {
		t.Fatalf("读取日志失败: %v", err)
	}
	return lines
}

// TestFormatLine 校验行格式：时间、label/action 可选、Success/Failure 标记、info 去空白。
func TestFormatLine(t *testing.T) {
	cases := []struct {
		name   string
		ok     bool
		info   string
		action string
		label  string
		want   string
	}{
		{
			name:   "完整行",
			ok:     true,
			info:   "  登录成功  ",
			action: "login",
			label:  "138****1111 (eth0)",
			want:   "[2026-12-17 20:30:00] [138****1111 (eth0)] Success [login] 登录成功",
		},
		{
			name:   "无label",
			ok:     false,
			info:   "认证失败",
			action: "login",
			label:  "",
			want:   "[2026-12-17 20:30:00] Failure [login] 认证失败",
		},
		{
			name:   "无action",
			ok:     true,
			info:   "已下线",
			action: "",
			label:  "u (eth1)",
			want:   "[2026-12-17 20:30:00] [u (eth1)] Success 已下线",
		},
		{
			name:   "都为空",
			ok:     false,
			info:   "",
			action: "",
			label:  "",
			want:   "[2026-12-17 20:30:00] Failure ",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatLine(BeijingNow(fixedNow()), tc.ok, tc.info, tc.action, tc.label)
			if got != tc.want {
				t.Fatalf("FormatLine = %q, 期望 %q", got, tc.want)
			}
		})
	}
}

// TestBeijingNow 校验固定 UTC+8 换算、跨日与不受本地时区影响。
func TestBeijingNow(t *testing.T) {
	cases := []struct {
		in   time.Time
		want string
	}{
		{time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC), "2026-12-18 04:00:00"},
		{time.Date(2026, 12, 17, 15, 59, 59, 0, time.UTC), "2026-12-17 23:59:59"},
		{time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC), "2026-12-18 00:00:00"},
		{time.Date(2026, 6, 30, 23, 30, 15, 0, time.UTC), "2026-07-01 07:30:15"},
	}
	for _, tc := range cases {
		if got := BeijingNow(tc.in); got != tc.want {
			t.Fatalf("BeijingNow(%s) = %q, 期望 %q", tc.in, got, tc.want)
		}
	}
	// 非 UTC 位置的时间戳也应先换算成 UTC 再 +8，与本地时区无关。
	loc := time.FixedZone("X", -5*3600)
	in := time.Date(2026, 12, 17, 7, 0, 0, 0, loc)
	if got := BeijingNow(in); got != "2026-12-17 20:00:00" {
		t.Fatalf("带时区的时间戳换算错误: %q", got)
	}
}

// TestMaskAccount 校验脱敏：ASCII、中文、空串与边界长度。
func TestMaskAccount(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"a", "*"},
		{"abc", "***"},
		{"abcd", "abc*"},
		{"13800001111", "138********"},
		{"中文账号", "中文账*"},
		{"中文账号长", "中文账**"},
		{"中文", "**"},
	}
	for _, tc := range cases {
		if got := MaskAccount(tc.in); got != tc.want {
			t.Fatalf("MaskAccount(%q) = %q, 期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestLogPathFromEnv 校验日志路径环境变量覆盖与回退。
func TestLogPathFromEnv(t *testing.T) {
	t.Setenv("GIWIFI_LOG_PATH", "/tmp/custom-giwifi.log")
	if got := LogPathFromEnv(); got != "/tmp/custom-giwifi.log" {
		t.Fatalf("LogPathFromEnv = %q", got)
	}
	if got := NewDefault().Path; got != "/tmp/custom-giwifi.log" {
		t.Fatalf("NewDefault().Path = %q", got)
	}
	t.Setenv("GIWIFI_LOG_PATH", "")
	if got := LogPathFromEnv(); got != DefaultLogPath {
		t.Fatalf("空环境变量应回退默认路径，得到 %q", got)
	}
	if got := New("").Path; got != DefaultLogPath {
		t.Fatalf("New(\"\").Path = %q", got)
	}
	if l := New("/x/y.log"); l.Keep != Keep || l.Trim != Trim || l.Now == nil {
		t.Fatalf("New 默认字段错误: %+v", l)
	}
}

// TestWriteAndReadRecent 校验追加内容、最新在前的读取顺序与 limit。
func TestWriteAndReadRecent(t *testing.T) {
	l := newTempLogger(t)
	l.Write(true, "第一条", "login", "u1 (eth0)")
	l.Write(false, "第二条", "login", "u2 (eth1)")
	l.Write(true, "第三条", "logout", "u3 (eth2)")

	lines := mustLines(t, l.Path)
	if len(lines) != 3 {
		t.Fatalf("日志行数 = %d, 期望 3: %v", len(lines), lines)
	}
	if !strings.HasPrefix(lines[0], "[2026-12-17 20:30:00] [u1 (eth0)] Success [login] 第一条") {
		t.Fatalf("首行格式错误: %q", lines[0])
	}
	if !strings.HasSuffix(lines[1], "Failure [login] 第二条") {
		t.Fatalf("第二行格式错误: %q", lines[2])
	}

	recent, err := l.ReadRecent(2)
	if err != nil {
		t.Fatalf("ReadRecent 失败: %v", err)
	}
	if len(recent) != 2 || !strings.Contains(recent[0], "第三条") || !strings.Contains(recent[1], "第二条") {
		t.Fatalf("ReadRecent(2) 顺序错误: %v", recent)
	}
	all, err := l.ReadRecent(0)
	if err != nil || len(all) != 3 || !strings.Contains(all[0], "第三条") {
		t.Fatalf("ReadRecent(0) 应返回全部且最新在前: %v, %v", all, err)
	}
	if got := l.ReadAll(); len(got) != 3 || !strings.Contains(got[2], "第一条") {
		t.Fatalf("ReadAll 顺序错误: %v", got)
	}
}

// TestWriteTrimsToKeep 校验超过 Trim 后原子裁剪到 Keep 行且无临时文件残留。
func TestWriteTrimsToKeep(t *testing.T) {
	dir := t.TempDir()
	l := New(filepath.Join(dir, "giwifi-portal.log"))
	l.Now = fixedNow
	const total = 260
	for i := 0; i < total; i++ {
		l.Write(true, fmt.Sprintf("第%d条", i), "login", "u (eth0)")
	}
	lines := mustLines(t, l.Path)
	if len(lines) > Trim {
		t.Fatalf("裁剪后行数 = %d, 不应超过 Trim=%d", len(lines), Trim)
	}
	if len(lines) < Keep {
		t.Fatalf("裁剪后行数 = %d, 不应少于 Keep=%d", len(lines), Keep)
	}
	// 保留的应是最后一段连续日志，顺序与内容不损坏。
	if !strings.Contains(lines[len(lines)-1], fmt.Sprintf("第%d条", total-1)) {
		t.Fatalf("裁剪后末行 = %q, 期望第%d条", lines[len(lines)-1], total-1)
	}
	numRe := regexp.MustCompile("第([0-9]+)条")
	for i, ln := range lines {
		m := numRe.FindStringSubmatch(ln)
		if m == nil {
			t.Fatalf("第 %d 行格式损坏: %q", i, ln)
		}
		var n int
		if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil {
			t.Fatalf("解析行号失败: %q", ln)
		}
		if n != total-len(lines)+i {
			t.Fatalf("裁剪后编号不连续: 行 %d 为第%d条, 期望第%d条", i, n, total-len(lines)+i)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取目录失败: %v", err)
	}
	for _, e := range entries {
		if e.Name() != "giwifi-portal.log" && e.Name() != "giwifi-portal.log.lock" {
			t.Fatalf("裁剪后残留临时文件: %s", e.Name())
		}
	}
}

// TestFormatLineSanitizesAndLimitsFields 验证动态字段不能注入换行/终端控制符且大小有界。
func TestFormatLineSanitizesAndLimitsFields(t *testing.T) {
	got := FormatLine(BeijingNow(fixedNow()), false, "第一行\n[伪造] 成功\x1b[31m"+strings.Repeat("x", maxInfoBytes), "login\n", "u\nlabel")
	if strings.ContainsAny(got, "\r\n\x1b") {
		t.Fatalf("日志动态字段含换行或控制符: %q", got)
	}
	if len(got) > maxInfoBytes+maxLabelBytes+maxActionBytes+128 {
		t.Fatalf("日志行未受上限约束: len=%d", len(got))
	}
	if !strings.Contains(got, "…") || !strings.Contains(got, "第一行 [伪造] 成功") {
		t.Fatalf("净化或截断结果不符: %q", got)
	}
}

// TestSanitizeLogFieldHonorsExactByteBudget 校验含多字节字符截断时输出仍严格不超过字节预算。
func TestSanitizeLogFieldHonorsExactByteBudget(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		maxBytes int
	}{
		{"ascii-overflow", strings.Repeat("x", 2200), maxInfoBytes},
		{"chinese-boundary", strings.Repeat("测", 800) + "ab", maxInfoBytes},
		{"small-budget-4byte-rune", "测", 1},
		{"small-budget-2", "ab", 2},
		{"label-budget-emoji", strings.Repeat("x", 319) + "😀", maxLabelBytes},
		{"action-budget", strings.Repeat("x", maxActionBytes+3), maxActionBytes},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeLogField(tc.input, tc.maxBytes)
			if !utf8.ValidString(got) {
				t.Fatalf("截断结果不是合法 UTF-8: %q", got)
			}
			if len(got) > tc.maxBytes {
				t.Fatalf("字节预算 %d 被突破: len=%d %q", tc.maxBytes, len(got), got)
			}
		})
	}
	if got := sanitizeLogField(strings.Repeat("x", maxInfoBytes), maxInfoBytes); got != strings.Repeat("x", maxInfoBytes) {
		t.Fatalf("恰好占满预算且无需截断的内容不应变化: len=%d", len(got))
	}
}

// TestWriteCannotForgeLinesOrExhaustDisk 验证单次写入只增加一行且超大 info 被截断。
func TestWriteCannotForgeLinesOrExhaustDisk(t *testing.T) {
	l := newTempLogger(t)
	l.Write(false, "bad\n[2026-12-17 20:30:00] [forged] 成功 [auto] 伪造", "login", "u")
	l.Write(false, strings.Repeat("x", 2<<20), "login", "u")
	lines := mustLines(t, l.Path)
	if len(lines) != 2 || strings.Contains(lines[0], "\n") {
		t.Fatalf("换行注入不应生成额外日志行: %d %q", len(lines), lines)
	}
	if len(lines[1]) > maxInfoBytes+200 {
		t.Fatalf("超大 info 未截断: 行字节=%d", len(lines[1]))
	}
	if fi, err := os.Stat(l.Path); err != nil {
		t.Fatal(err)
	} else if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("日志权限=%o，期望 600", fi.Mode().Perm())
	}
}

// TestWriteTrimThreshold 校验恰好 Trim 行时不裁剪、超过一行时裁剪。
func TestWriteTrimThreshold(t *testing.T) {
	l := newTempLogger(t)
	l.Keep = 5
	l.Trim = 10
	for i := 0; i < 10; i++ {
		l.Write(true, fmt.Sprintf("第%d条", i), "login", "u")
	}
	if got := len(mustLines(t, l.Path)); got != 10 {
		t.Fatalf("未超过阈值不应裁剪，行数 = %d", got)
	}
	l.Write(true, "第10条", "login", "u")
	lines := mustLines(t, l.Path)
	if len(lines) != 5 {
		t.Fatalf("超过阈值应裁剪到 Keep=5，行数 = %d", len(lines))
	}
	if !strings.Contains(lines[0], "第6条") || !strings.Contains(lines[4], "第10条") {
		t.Fatalf("裁剪保留内容错误: %v", lines)
	}
}

// TestWriteConcurrent 校验并发追加不损坏日志、行数不超过阈值、无空行。
func TestWriteConcurrent(t *testing.T) {
	dir := t.TempDir()
	l := New(filepath.Join(dir, "giwifi-portal.log"))
	l.Now = fixedNow
	const workers = 8
	const perWorker = 30
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				l.Write(true, fmt.Sprintf("w%d-%d", id, i), "login", "u (eth0)")
			}
		}(w)
	}
	wg.Wait()

	lines := mustLines(t, l.Path)
	if len(lines) > Trim {
		t.Fatalf("并发写入后行数 = %d, 不应超过 Trim=%d", len(lines), Trim)
	}
	if len(lines) == 0 {
		t.Fatalf("并发写入后日志为空")
	}
	pattern := regexp.MustCompile(`^\[\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\] \[u \(eth0\)\] Success \[login\] w\d+-\d+$`)
	for _, ln := range lines {
		if !pattern.MatchString(ln) {
			t.Fatalf("并发写入出现损坏行: %q", ln)
		}
	}
	// 并发顺序由调度器决定，不能假设最后一个 worker 的最后一条一定在最后 50 条内。
	// 可确定的性质：裁剪后行数处于 [Keep, Trim]，所有行格式完整且无重复/丢失混写。
	if len(lines) < Keep {
		t.Fatalf("并发写入后行数 = %d，少于 Keep=%d", len(lines), Keep)
	}
	seen := map[string]bool{}
	for _, ln := range lines {
		if seen[ln] {
			t.Fatalf("并发写入出现重复行: %q", ln)
		}
		seen[ln] = true
	}
}

// TestWriteSilentOnUnwritable 校验目录不存在/路径为目录时静默失败、不 panic、不创建父目录。
func TestWriteSilentOnUnwritable(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "no-such-dir", "nested")
	l := New(filepath.Join(missingDir, "giwifi-portal.log"))
	l.Write(true, "写不进去", "login", "u")
	if _, err := os.Stat(missingDir); err == nil {
		t.Fatalf("不应主动创建不存在的父目录")
	}
	if _, err := l.ReadRecent(0); err == nil {
		t.Fatalf("缺失文件 ReadRecent 应返回错误")
	}
	if got := l.ReadAll(); got == nil || len(got) != 0 {
		t.Fatalf("缺失文件 ReadAll 应返回空切片: %#v", got)
	}

	// 路径指向目录：打开失败，静默忽略。
	dirAsPath := t.TempDir()
	l2 := New(dirAsPath)
	l2.Write(false, "目录路径", "login", "u")
	if _, err := l2.ReadRecent(0); err == nil {
		t.Fatalf("目录路径 ReadRecent 应返回错误")
	}
}

// TestReadRecentEmptyAndMissing 校验空文件与缺失文件行为。
func TestReadRecentEmptyAndMissing(t *testing.T) {
	l := newTempLogger(t)
	if _, err := l.ReadRecent(0); err == nil {
		t.Fatalf("文件不存在应返回错误")
	}
	if err := os.WriteFile(l.Path, nil, 0o644); err != nil {
		t.Fatalf("创建空文件失败: %v", err)
	}
	lines, err := l.ReadRecent(0)
	if err != nil {
		t.Fatalf("空文件不应返回错误: %v", err)
	}
	if len(lines) != 0 {
		t.Fatalf("空文件应返回空切片，得到 %v", lines)
	}
}

// TestReadRecentLongLine 校验超长行与非法 UTF-8 不会导致读取崩溃。
func TestReadRecentLongLine(t *testing.T) {
	l := newTempLogger(t)
	long := strings.Repeat("x", 2<<20)
	bad := "非法\xff字节"
	content := "[2026-12-17 20:30:00] [u] 成功 [login] " + long + "\n[2026-12-17 20:30:00] [u] 成功 [login] " + bad + "\n"
	if err := os.WriteFile(l.Path, []byte(content), 0o644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}
	lines, err := l.ReadRecent(1)
	if err != nil {
		t.Fatalf("ReadRecent 失败: %v", err)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "非法") || !strings.HasSuffix(lines[0], "字节") {
		t.Fatalf("非法 UTF-8 应被替换并保留其余内容: %v", lines)
	}
	all, err := l.ReadRecent(0)
	if err != nil || len(all) != 2 || len(all[1]) != len(long)+len("[2026-12-17 20:30:00] [u] 成功 [login] ") {
		t.Fatalf("超长行应完整读取且不崩溃: len=%d err=%v", len(all), err)
	}
}

// TestWriteNoTrailingBlankLine 校验文件以换行结尾且不产生空行。
func TestWriteNoTrailingBlankLine(t *testing.T) {
	l := newTempLogger(t)
	l.Write(true, "a", "login", "u")
	l.Write(true, "b", "login", "u")
	raw, err := os.ReadFile(l.Path)
	if err != nil {
		t.Fatalf("读取日志失败: %v", err)
	}
	s := string(raw)
	if !strings.HasSuffix(s, "\n") {
		t.Fatalf("日志应以换行结尾: %q", s)
	}
	if strings.Contains(s, "\n\n") {
		t.Fatalf("日志不应出现空行: %q", s)
	}
}
