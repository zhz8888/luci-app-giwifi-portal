// Package logfile 实现认证日志的追加、脱敏、滚动裁剪与读取。
//
// 日志行为与参考 Python 实现保持一致：固定北京时间（UTC+8，不依赖 tzdata）、
// 单行 O_APPEND 原子追加、超过阈值时写临时文件再原子替换、账号脱敏、
// 任何 I/O 错误静默忽略（日志失败不影响业务）。
package logfile

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// Keep 是裁剪后保留的最新日志行数。
	Keep = 50
	// Trim 是触发裁剪的行数阈值。
	Trim = 100
	// DefaultLogPath 是生产环境日志路径；测试可用 GIWIFI_LOG_PATH 覆盖。
	DefaultLogPath = "/var/log/giwifi-portal.log"
	// envLogPath 是日志路径覆盖环境变量，与 GIWIFI_UCI_PATH 同一约定。
	envLogPath = "GIWIFI_LOG_PATH"

	// logPerm 是新建或覆写日志文件的权限（仅当前用户可读写）。
	logPerm = 0o600
	// 写入日志前对动态字段施加的字节上限，避免远端 info 或异常输入耗尽日志所在 tmpfs。
	maxInfoBytes   = 2048
	maxLabelBytes  = 320
	maxActionBytes = 32
)

// beijingOffsetSeconds 是北京时间的固定偏移（UTC+8），避免依赖 tzdata。
const beijingOffsetSeconds = 8 * 3600

// pathLocks 保证同进程内同一路径串行；Linux 生产另用独立锁文件的 flock 串行跨进程追加/裁剪。
var (
	// pathLocksMu 保护 pathLocks 映射的并发访问。
	pathLocksMu sync.Mutex
	// pathLocks 为每个日志路径缓存独立互斥，保证同路径写入串行。
	pathLocks = make(map[string]*sync.Mutex)
)

// lockFor 取得指定日志路径对应的互斥对象，按需创建。
func lockFor(path string) *sync.Mutex {
	pathLocksMu.Lock()
	defer pathLocksMu.Unlock()
	mu, ok := pathLocks[path]
	if !ok {
		mu = &sync.Mutex{}
		pathLocks[path] = mu
	}
	return mu
}

// LogPathFromEnv 返回 GIWIFI_LOG_PATH 指定的日志路径，未设置时用默认路径。
func LogPathFromEnv() string {
	if v := os.Getenv(envLogPath); v != "" {
		return v
	}
	return DefaultLogPath
}

// Logger 是日志写入器；请使用 New/NewDefault 构造。
type Logger struct {
	Path string
	Now  func() time.Time
	Keep int
	Trim int
}

// New 构造日志写入器；path 为空时使用默认路径。
func New(path string) *Logger {
	if path == "" {
		path = DefaultLogPath
	}
	return &Logger{
		Path: path,
		Now:  time.Now,
		Keep: Keep,
		Trim: Trim,
	}
}

// NewDefault 按环境变量/默认路径构造日志写入器。
func NewDefault() *Logger {
	return New(LogPathFromEnv())
}

// keepLines 返回裁剪后应保留的日志行数，未配置时用 Keep。
func (l *Logger) keepLines() int {
	if l == nil || l.Keep <= 0 {
		return Keep
	}
	return l.Keep
}

// trimAt 返回触发裁剪的行数阈值，未配置时用 Trim。
func (l *Logger) trimAt() int {
	if l == nil || l.Trim <= 0 {
		return Trim
	}
	return l.Trim
}

// now 返回日志记录使用的当前时间，测试可注入时钟。
func (l *Logger) now() time.Time {
	if l == nil || l.Now == nil {
		return time.Now()
	}
	return l.Now()
}

// MaskAccount 对账号脱敏：保留前 3 个字符，其余替换为 *；长度不超过 3 时全部替换。
// 按 rune 处理，保证中文账号的字符数正确。
func MaskAccount(name string) string {
	runes := []rune(name)
	if len(runes) <= 3 {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[:3]) + strings.Repeat("*", len(runes)-3)
}

// BeijingNow 返回固定 UTC+8 的时间戳字符串（格式 YYYY-MM-DD HH:MM:SS），
// 不使用本地时区与 tzdata。
func BeijingNow(now time.Time) string {
	return now.UTC().Add(time.Duration(beijingOffsetSeconds) * time.Second).Format("2006-01-02 15:04:05")
}

// FormatLine 生成一行日志：[时间] [label] Success/Failure [action] info。
// label 为空时不输出 [label]，action 为空时不输出 [action]；info 去首尾空白。
// 所有动态字段先净化 CR/LF、Unicode 行分隔符及控制字符，再按字节上限做 rune 安全截断。
func FormatLine(now string, ok bool, info, action, label string) string {
	tag := "Success"
	if !ok {
		tag = "Failure"
	}
	info = strings.TrimSpace(sanitizeLogField(info, maxInfoBytes))
	action = sanitizeLogField(action, maxActionBytes)
	label = sanitizeLogField(label, maxLabelBytes)
	var b strings.Builder
	b.WriteString("[")
	b.WriteString(now)
	b.WriteString("] ")
	if label != "" {
		b.WriteString("[")
		b.WriteString(label)
		b.WriteString("] ")
	}
	b.WriteString(tag)
	b.WriteString(" ")
	if action != "" {
		b.WriteString("[")
		b.WriteString(action)
		b.WriteString("] ")
	}
	b.WriteString(info)
	return b.String()
}

// sanitizeLogField 将换行、回车、行分隔符和控制字符替换为空格，并在超过字节预算时
// 以省略号截断到合法 UTF-8 边界，防止日志行伪造与终端转义注入。返回值为合法 UTF-8，
// 且正数 maxBytes 下输出字节数严格不超过该预算（不足省略号空间时不追加省略号）。
func sanitizeLogField(s string, maxBytes int) string {
	out := make([]byte, 0, maxBytes)
	if maxBytes <= 0 {
		out = make([]byte, 0, len(s))
	}
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' || unicode.IsControl(r) {
			r = ' '
		}
		need := utf8.RuneLen(r)
		if maxBytes > 0 && len(out)+need > maxBytes {
			if maxBytes >= len("…") {
				limit := maxBytes - len("…")
				if len(out) > limit {
					cut := limit
					for cut > 0 && cut < len(out) && !utf8.RuneStart(out[cut]) {
						cut--
					}
					out = out[:cut]
				}
				out = append(out, "…"...)
			} else {
				cut := maxBytes
				if cut > len(out) {
					cut = len(out)
				}
				for cut > 0 && cut < len(out) && !utf8.RuneStart(out[cut]) {
					cut--
				}
				out = out[:cut]
			}
			return string(out)
		}
		out = utf8.AppendRune(out, r)
	}
	return string(out)
}

// Write 追加一条认证日志；任何 I/O 错误都静默忽略，不会 panic，也不会破坏原日志。
func (l *Logger) Write(ok bool, info, action, label string) {
	if l == nil || l.Path == "" {
		return
	}
	line := FormatLine(BeijingNow(l.now()), ok, info, action, label)

	mu := lockFor(l.Path)
	mu.Lock()
	defer mu.Unlock()
	unlock, lockErr := acquireFileLock(l.Path + ".lock")
	if lockErr != nil {
		return
	}
	defer unlock()

	f, err := os.OpenFile(l.Path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, logPerm)
	if err != nil {
		return // 目录不存在或无权限：静默忽略，不主动创建父目录
	}
	_ = f.Chmod(logPerm) // 既有日志一并收紧为 0600；失败不影响认证主流程。
	// 持有跨进程锁时一次性写入整行（含换行），后续裁剪也不会与其它进程的追加交叠。
	if _, werr := f.WriteString(line + "\n"); werr != nil {
		_ = f.Close()
		return
	}
	if cerr := f.Close(); cerr != nil {
		return
	}

	l.trimIfNeeded()
}

// trimIfNeeded 在行数超过 Trim 时，把最近 Keep 行写入同目录临时文件后原子替换。
// 调用方必须持有该路径的锁。失败时清理临时文件并保留原日志。
func (l *Logger) trimIfNeeded() {
	lines, err := readLines(l.Path)
	if err != nil {
		return
	}
	trimAt := l.trimAt()
	if len(lines) <= trimAt {
		return
	}
	keepN := l.keepLines()
	if keepN > len(lines) {
		keepN = len(lines)
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.Path), ".giwifi-portal-*.log")
	if err != nil {
		return // 无法创建临时文件：保留原日志，静默放弃裁剪
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	var body strings.Builder
	for _, ln := range lines[len(lines)-keepN:] {
		body.WriteString(ln)
		body.WriteString("\n")
	}
	if _, werr := tmp.WriteString(body.String()); werr != nil {
		cleanup()
		return
	}
	if serr := tmp.Sync(); serr != nil {
		cleanup()
		return
	}
	if cerr := tmp.Close(); cerr != nil {
		_ = os.Remove(tmpName)
		return
	}
	// 临时文件由 CreateTemp 以 0600 创建，恢复成日志权限（失败不影响裁剪）。
	_ = os.Chmod(tmpName, logPerm)
	if rerr := os.Rename(tmpName, l.Path); rerr != nil {
		_ = os.Remove(tmpName)
		return
	}
}

// readLines 按行读取文件：使用 bufio.Reader 避免超长行触发 Scanner 上限，
// 非法 UTF-8 字节替换为 U+FFFD。返回的行不含换行符，末尾空行不计入。
func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	lines := make([]string, 0, 16)
	br := bufio.NewReaderSize(f, 64*1024)
	for {
		chunk, rerr := br.ReadString('\n')
		if chunk != "" {
			chunk = strings.TrimSuffix(chunk, "\n")
			chunk = strings.TrimSuffix(chunk, "\r")
			lines = append(lines, strings.ToValidUTF8(chunk, "\uFFFD"))
		}
		if rerr != nil {
			if rerr == io.EOF {
				return lines, nil
			}
			return nil, rerr
		}
	}
}

// ReadRecent 返回最新在前的最近 limit 条日志；limit<=0 时使用 Keep。
// 文件不存在或读取失败时返回错误。
func (l *Logger) ReadRecent(limit int) ([]string, error) {
	if l == nil || l.Path == "" {
		return nil, os.ErrInvalid
	}
	if limit <= 0 {
		limit = l.keepLines()
	}
	lines, err := readLines(l.Path)
	if err != nil {
		return nil, err
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	out := make([]string, 0, len(lines))
	for i := len(lines) - 1; i >= 0; i-- {
		out = append(out, lines[i])
	}
	return out, nil
}

// ReadAll 返回全部日志行（最新在前）；错误静默忽略并返回空切片。
func (l *Logger) ReadAll() []string {
	if l == nil || l.Path == "" {
		return []string{}
	}
	lines, err := readLines(l.Path)
	if err != nil {
		return []string{}
	}
	out := make([]string, 0, len(lines))
	for i := len(lines) - 1; i >= 0; i-- {
		out = append(out, lines[i])
	}
	return out
}
