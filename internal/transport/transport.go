// Package transport 实现与 Python 参考实现（http.client）等价的 HTTP/HTTPS 请求器。
//
// 严格保持旧版 HTTP 语义：
//   - 不跟随重定向（3xx 原样返回）；
//   - 不使用环境代理（Proxy 显式置 nil，不读 HTTP_PROXY 等）；
//   - 不自动协商/解压 gzip（DisableCompression=true）；
//   - 不使用 cookie jar（仅调用方显式给出的 Cookie 头）；
//   - 不协商 HTTP/2（TLSNextProto 置为空 map，强制 HTTP/1.1）；
//   - 标准 TLS 证书链与主机名校验（绝不 InsecureSkipVerify）；
//   - 每次请求独立构建 Transport/Client，避免跨账号连接复用；
//   - 超时与响应体上限有界，错误按类别映射为稳定的 *Error。
//
// Linux 下可按出接口绑定发包：先 SO_BINDTODEVICE，再绑定该接口源 IPv4，
// 最后 connect（net.Dialer.Control 在 connect 之前执行）。绑定失败直接返回
// 错误，绝不回退系统默认路由——多 WAN 下默认路由可能属于另一条 WAN，
// 认证请求从错误出口发出会被 Portal 当成异常来源并限流。
// 非 Linux 平台忽略接口绑定，与参考实现在缺少 SO_BINDTODEVICE 时跳过绑定的
// 行为保持一致（现有 Python 端到端测试即在非 Linux 上用 interface=lo 运行）。
package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

// 稳定的错误类别。业务层据此映射日志文案与退避策略，不要依赖错误文本。
const (
	// KindInvalidURL URL 非法（解析失败、非 http/https、缺少主机名）。
	KindInvalidURL = "invalid_url"
	// KindTimeout 请求或连接超时（含 context deadline）。
	KindTimeout = "timeout"
	// KindCanceled 调用方 context 被取消。
	KindCanceled = "canceled"
	// KindTLS TLS 握手或证书校验失败。
	KindTLS = "tls"
	// KindHostUnreach 主机/网络不可达（EHOSTUNREACH/ENETUNREACH 等）。
	KindHostUnreach = "host_unreach"
	// KindNetwork 其他连接类失败（拒绝连接、连接重置、解析失败等）。
	KindNetwork = "network"
	// KindBodyTooLarge 响应体超过 MaxBodyBytes 上限。
	KindBodyTooLarge = "body_too_large"
	// KindBind 绑定出接口/源地址失败（绝不回退默认路由）。
	KindBind = "bind"
)

// 默认参数：与参考实现保持一致（超时 10s；响应体上限为本实现新增的保护）。
const (
	// DefaultTimeout 默认单次请求超时。
	DefaultTimeout = 10 * time.Second
	// DefaultMaxBodyBytes 默认响应体读取上限（4 MiB）。
	DefaultMaxBodyBytes int64 = 4 << 20
)

// Error 是 transport 的稳定错误类型，Kind 取自 Kind* 常量，Err 保留底层错误
// （可用 errors.Is/errors.As 继续判定 errno、x509 错误等）。
type Error struct {
	Kind string
	Op   string
	Err  error
}

// Error 实现 error 接口。
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	msg := "transport"
	if e.Op != "" {
		msg += ": " + e.Op
	}
	msg += ": " + e.Kind
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap 保留底层错误，供 errors.Is/errors.As 使用。
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// KindOf 返回错误链上 *Error 的类别；不是 transport 错误时返回空串。
func KindOf(err error) string {
	var te *Error
	if errors.As(err, &te) && te != nil {
		return te.Kind
	}
	return ""
}

// BindError 表示绑定出接口失败（SO_BINDTODEVICE 或源地址绑定被拒绝）。
// 该错误绝不能触发默认路由回退。
type BindError struct {
	Interface string
	Err       error
}

// Error 实现 error 接口。
func (e *BindError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("transport: failed to bind interface %s: %v", e.Interface, e.Err)
}

// Unwrap 保留底层错误。
func (e *BindError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Request 描述一次请求。Interface 非空时（仅 Linux）绑定该出接口。
type Request struct {
	Method    string
	URL       string
	Headers   map[string]string
	Body      []byte
	Timeout   time.Duration
	Interface string
}

// Response 是传输层结果。非 2xx/3xx 不视为传输错误，由上层判定业务结果。
type Response struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

// GetHeader 返回指定响应头的值（大小写不敏感，多个值以逗号合并）。
func (r *Response) GetHeader(name string) string {
	if r == nil || r.Headers == nil {
		return ""
	}
	values := r.Headers.Values(name)
	if len(values) == 0 {
		return ""
	}
	return strings.Join(values, ", ")
}

// Options 构造 Client 的可选参数，零值即使用默认行为。
type Options struct {
	// InterfaceIPv4 返回接口当前 IPv4 地址；nil 时用标准库实现。
	InterfaceIPv4 func(iface string) string
	// RootCAs 覆盖 TLS 根证书池；nil 时使用系统根证书（标准校验）。
	RootCAs *x509.CertPool
	// MaxBodyBytes 响应体读取上限；<=0 时取 DefaultMaxBodyBytes。
	MaxBodyBytes int64
	// Timeout 默认请求超时；<=0 时取 DefaultTimeout。
	Timeout time.Duration
	// Control 覆盖平台默认的连接控制（测试/特殊场景用）；非 nil 时不执行
	// SO_BINDTODEVICE 绑定，由调用方自行实现。
	Control func(network, address string, c syscall.RawConn) error
	// DialContext 覆盖拨号实现（测试桩用）；非 nil 时忽略接口绑定。
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	// LookupIPAddr 解析目标主机名（测试可注入）；nil 时使用 net.DefaultResolver。
	LookupIPAddr func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Client 是每账号可复用的请求器；内部无共享连接池，Do 之间互不影响。
type Client struct {
	ifaceIPv4    func(iface string) string
	rootCAs      *x509.CertPool
	maxBodyBytes int64
	timeout      time.Duration
	control      func(network, address string, c syscall.RawConn) error
	dialHook     func(ctx context.Context, network, addr string) (net.Conn, error)
	lookupIPAddr func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// New 构造 Client；零值 Options 等价于默认配置。
func New(opts Options) *Client {
	c := &Client{
		ifaceIPv4:    opts.InterfaceIPv4,
		rootCAs:      opts.RootCAs,
		maxBodyBytes: opts.MaxBodyBytes,
		timeout:      opts.Timeout,
		control:      opts.Control,
		dialHook:     opts.DialContext,
		lookupIPAddr: opts.LookupIPAddr,
	}
	if c.ifaceIPv4 == nil {
		c.ifaceIPv4 = defaultInterfaceIPv4
	}
	if c.maxBodyBytes <= 0 {
		c.maxBodyBytes = DefaultMaxBodyBytes
	}
	if c.timeout <= 0 {
		c.timeout = DefaultTimeout
	}
	if c.lookupIPAddr == nil {
		c.lookupIPAddr = net.DefaultResolver.LookupIPAddr
	}
	return c
}

// Do 执行一次请求。HTTP 非 2xx 不返回错误（返回 Response 由上层判定）。
func (c *Client) Do(ctx context.Context, req Request) (*Response, error) {
	if c == nil {
		return nil, &Error{Kind: KindNetwork, Op: "do", Err: errors.New("nil client")}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		if err == nil {
			err = fmt.Errorf("invalid URL: %q", req.URL)
		}
		return nil, &Error{Kind: KindInvalidURL, Op: method, Err: err}
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = c.timeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var body io.Reader
	if len(req.Body) > 0 {
		body = bytes.NewReader(req.Body)
	}
	hreq, err := http.NewRequestWithContext(reqCtx, method, req.URL, body)
	if err != nil {
		return nil, &Error{Kind: KindInvalidURL, Op: method, Err: err}
	}
	hasUA := false
	for k, v := range req.Headers {
		switch {
		case strings.EqualFold(k, "User-Agent"):
			hasUA = true
			hreq.Header.Set(k, v)
		case strings.EqualFold(k, "Host"):
			// 显式 Host 头必须写到 Request.Host，否则 net/http 会忽略。
			hreq.Host = v
		default:
			hreq.Header.Set(k, v)
		}
	}
	if !hasUA {
		// 参考实现（http.client）默认不发送 User-Agent；Go 会自动补默认 UA，
		// 这里显式写入空值以抑制（Transport 见到空 User-Agent 就不发送）。
		hreq.Header.Set("User-Agent", "")
	}

	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           c.dialContextFor(req.Interface),
		ForceAttemptHTTP2:     false,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		DisableCompression:    true,
		TLSClientConfig:       &tls.Config{RootCAs: c.rootCAs},
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          1,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Do(hreq)
	if err != nil {
		return nil, c.classify(err, method)
	}
	defer resp.Body.Close()
	limit := c.maxBodyBytes
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if rerr != nil {
		return nil, c.classify(rerr, method)
	}
	if int64(len(data)) > limit {
		return nil, &Error{
			Kind: KindBodyTooLarge,
			Op:   method,
			Err:  fmt.Errorf("response body exceeds limit of %d bytes", limit),
		}
	}
	headers := make(http.Header, len(resp.Header))
	for k, vs := range resp.Header {
		headers[k] = append([]string(nil), vs...)
	}
	return &Response{StatusCode: resp.StatusCode, Headers: headers, Body: data}, nil
}

// ProbeTCP 做一次 TCP 连通性探测（对应参考实现的 _probe_connectivity）。
// address 形如 host:port；Linux 下按 iface 绑定出接口与源 IPv4，
// 绑定失败返回错误而绝不回退默认路由；非 Linux 忽略 iface。
func (c *Client) ProbeTCP(ctx context.Context, address, iface string, timeout time.Duration) error {
	if c == nil {
		return &Error{Kind: KindNetwork, Op: "probe", Err: errors.New("nil client")}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		return &Error{Kind: KindInvalidURL, Op: "probe", Err: err}
	}
	if timeout <= 0 {
		timeout = c.timeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dial := c.dialContextFor(iface)
	conn, err := dial(reqCtx, "tcp", address)
	if err != nil {
		return c.classify(err, "probe")
	}
	_ = conn.Close()
	return nil
}

// dialContextFor 返回本次请求使用的拨号函数；每次请求独立构造 Dialer。
func (c *Client) dialContextFor(iface string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if c.dialHook != nil {
		return c.dialHook
	}
	d := c.newDialer(iface)
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if d.LocalAddr != nil && strings.HasPrefix(network, "tcp") {
			// 接口虽有 IPv4 源地址，但目标显式为 IPv6 字面量或 DNS 只返回 AAAA 记录时，
			// 不能强制 tcp4/IPv4 LocalAddr；改用仅保留出接口控制的 IPv6 拨号。
			if conn, handled, derr := c.dialIPv6Only(ctx, network, addr, d); handled {
				return conn, derr
			}
			// 已绑定 IPv4 源地址时必须显式走 tcp4，避免解析到 IPv6 后绑定失败。
			network = "tcp4"
		}
		conn, err := d.DialContext(ctx, network, addr)
		if err != nil && d.LocalAddr != nil && isLocalBindError(err) {
			return nil, &BindError{Interface: iface, Err: err}
		}
		return conn, err
	}
}

// dialIPv6Only 在目标没有可用 IPv4 地址时，使用不带 IPv4 LocalAddr、但仍带
// 出接口 Control 的 Dialer 拨号。返回值 handled=true 表示已接管本次拨号（无论成败）。
func (c *Client) dialIPv6Only(ctx context.Context, network, addr string, d *net.Dialer) (conn net.Conn, handled bool, err error) {
	host, port, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		return nil, false, nil
	}
	d6 := &net.Dialer{Timeout: d.Timeout, KeepAlive: d.KeepAlive, Control: d.Control}
	if literal, perr := netip.ParseAddr(host); perr == nil {
		if literal.Unmap().Is4() {
			return nil, false, nil
		}
		conn, err = d6.DialContext(ctx, network, addr)
		return conn, true, err
	}
	addrs, lookupErr := c.lookupIPAddr(ctx, host)
	if lookupErr != nil {
		// 保留标准 Dialer 的解析错误与重试行为。
		return nil, false, nil
	}
	var v6 []net.IPAddr
	for _, item := range addrs {
		if item.IP == nil {
			continue
		}
		if item.IP.To4() != nil {
			// 只要存在 A 记录就沿用原有按 IPv4 源地址绑定的 tcp4 路径。
			return nil, false, nil
		}
		if item.IP.To16() != nil {
			v6 = append(v6, item)
		}
	}
	if len(v6) == 0 {
		return nil, false, nil
	}
	var lastErr error
	for _, item := range v6 {
		host := item.IP.String()
		if item.Zone != "" {
			host += "%" + item.Zone
		}
		target := net.JoinHostPort(host, port)
		conn, lastErr = d6.DialContext(ctx, network, target)
		if lastErr == nil {
			return conn, true, nil
		}
		if ctx.Err() != nil {
			return nil, true, ctx.Err()
		}
	}
	return nil, true, lastErr
}

// isLocalBindError 判断拨号错误是否属于本地源地址绑定失败（而非远端连接失败）。
// 仅在 Dialer.LocalAddr 已设置时调用，用于把这类错误纳入 KindBind 契约。
func isLocalBindError(err error) bool {
	if errors.Is(err, syscall.EADDRNOTAVAIL) ||
		errors.Is(err, syscall.EADDRINUSE) ||
		errors.Is(err, syscall.EINVAL) {
		return true
	}
	// Windows 的 syscall 包导出的是虚构的 POSIX 兼容值，而网络栈返回
	// WSAEADDRNOTAVAIL(10049)/WSAEADDRINUSE(10048)/WSAEINVAL(10022)。
	// 生产环境仅 Linux，此分支保证跨平台测试与诊断分类一致。
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch uint32(errno) {
		case 10048, 10049, 10022:
			return true
		}
	}
	return false
}

// newDialer 构造按接口绑定的 Dialer。非 Linux 上平台绑定返回 nil，
// 即忽略接口（与参考实现跳过 SO_BINDTODEVICE 的行为一致）。
func (c *Client) newDialer(iface string) *net.Dialer {
	// KeepAlive 置负值：参考实现的裸 socket 未开启 SO_KEEPALIVE。
	d := &net.Dialer{Timeout: c.timeout, KeepAlive: -1}
	if iface == "" {
		return d
	}
	// 注入的 Control 优先（测试/特殊平台），否则用平台默认的 SO_BINDTODEVICE。
	ctl := c.control
	if ctl == nil {
		ctl = platformControl(iface)
	}
	if ctl == nil {
		// 非 Linux：忽略接口绑定，保持参考实现在无 SO_BINDTODEVICE 时的行为。
		return d
	}
	d.Control = func(network, address string, rc syscall.RawConn) error {
		return ctl(network, address, rc)
	}
	if src := c.ifaceIPv4(iface); src != "" {
		if ip := net.ParseIP(src); ip != nil && ip.To4() != nil {
			d.LocalAddr = &net.TCPAddr{IP: ip.To4()}
		}
	}
	return d
}

// classify 把底层错误映射为稳定的 *Error 类别，并保留 Unwrap 链。
func (c *Client) classify(err error, op string) *Error {
	if err == nil {
		return nil
	}
	var te *Error
	if errors.As(err, &te) && te != nil {
		return te
	}
	kind := KindNetwork
	var be *BindError
	switch {
	case errors.As(err, &be):
		kind = KindBind
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), isTimeout(err):
		kind = KindTimeout
	case errors.Is(err, context.Canceled):
		kind = KindCanceled
	case isTLSError(err):
		kind = KindTLS
	case errors.Is(err, syscall.EHOSTUNREACH),
		errors.Is(err, syscall.ENETUNREACH),
		errors.Is(err, syscall.EHOSTDOWN),
		errors.Is(err, syscall.ENETDOWN):
		kind = KindHostUnreach
	}
	return &Error{Kind: kind, Op: op, Err: err}
}

// isTimeout 判定底层错误是否为超时。
func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// isTLSError 判定错误是否来自 TLS 握手/证书校验。
func isTLSError(err error) bool {
	var (
		unknownAuthority x509.UnknownAuthorityError
		hostnameError    x509.HostnameError
		certInvalid      x509.CertificateInvalidError
		systemRoots      x509.SystemRootsError
		recordHeader     tls.RecordHeaderError
		alert            tls.AlertError
		verifyErr        *tls.CertificateVerificationError
	)
	if errors.As(err, &unknownAuthority) || errors.As(err, &hostnameError) ||
		errors.As(err, &certInvalid) || errors.As(err, &systemRoots) ||
		errors.As(err, &recordHeader) || errors.As(err, &alert) ||
		errors.As(err, &verifyErr) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:") ||
		strings.Contains(msg, "certificate")
}

// defaultInterfaceIPv4 用标准库读取接口第一个 IPv4 地址；失败返回空串。
func defaultInterfaceIPv4(iface string) string {
	if !validIfaceName(iface) {
		return ""
	}
	ni, err := net.InterfaceByName(iface)
	if err != nil {
		return ""
	}
	addrs, err := ni.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil {
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			return v4.String()
		}
	}
	return ""
}

// validIfaceName 校验 Linux 接口名安全字符集（与 netstate.ValidIfaceName 一致）。
// 该规则同时防止路径穿越与命令行选项注入，因此两个包各自保留一份。
func validIfaceName(iface string) bool {
	if iface == "" || iface == "." || iface == ".." || strings.HasPrefix(iface, "-") || len(iface) > 64 {
		return false
	}
	for _, r := range iface {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '.' || r == ':' || r == '@' || r == '-':
		default:
			return false
		}
	}
	return true
}
