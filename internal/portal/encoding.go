package portal

import "strings"

// upperHex 是百分号编码使用的大写十六进制数字表。
const upperHex = "0123456789ABCDEF"

// isURISafe 判断字节是否属于 JS encodeURIComponent 保留不编码的集合：
// A-Za-z0-9-_.!~*'()
func isURISafe(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '-', '_', '.', '!', '~', '*', '\'', '(', ')':
		return true
	}
	return false
}

// isQueryEscapeSafe 判断字节是否属于 Python urllib.parse.quote_plus 在 safe 为空时
// 保留不编码的集合：A-Za-z0-9-_.~
func isQueryEscapeSafe(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '-', '_', '.', '~':
		return true
	}
	return false
}

// writePercent 把单字节 c 按 %XX 形式写入构建器。
func writePercent(b *strings.Builder, c byte) {
	b.WriteByte('%')
	b.WriteByte(upperHex[c>>4])
	b.WriteByte(upperHex[c&0x0F])
}

// EncodeURIComponent 等价于 JavaScript encodeURIComponent：
// 安全字符 A-Za-z0-9-_.!~*'() 原样保留，其余按 UTF-8 字节编码为 %XX（大写十六进制）。
func EncodeURIComponent(s string) string {
	// 全为安全字符时直接返回原串，避免分配。
	safe := true
	for i := 0; i < len(s); i++ {
		if !isURISafe(s[i]) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isURISafe(c) {
			b.WriteByte(c)
		} else {
			writePercent(&b, c)
		}
	}
	return b.String()
}

// QueryEscape 等价于 Python urllib.parse.quote_plus 且 safe 为空（urlencode 的默认行为）：
// 空格编码为 +，安全字符为 A-Za-z0-9-_.~，其余按 UTF-8 字节编码为 %XX（大写）。
// 注意它不同于 JS encodeURIComponent：! * ' ( ) 等字符会被转义，且空格为 +。
func QueryEscape(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('+')
		case isQueryEscapeSafe(c):
			b.WriteByte(c)
		default:
			writePercent(&b, c)
		}
	}
	return b.String()
}

// Field 是一个表单字段（名称与值均未编码）。切片顺序即表单序列化顺序。
type Field struct {
	Name  string
	Value string
}

// EncodeFormFields 等价于 Python urllib.parse.urlencode(pairs)：
// 按给定顺序输出 name=value 并用 & 连接；name 与 value 都按 QueryEscape
// （quote_plus，safe 为空）转义，空值也保留为 name=。
func EncodeFormFields(fields []Field) string {
	var b strings.Builder
	for i, f := range fields {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(QueryEscape(f.Name))
		b.WriteByte('=')
		b.WriteString(QueryEscape(f.Value))
	}
	return b.String()
}

// EncodeAuthBody 构造 authLogin/reBindMac 的请求体：
// 等价于 Python urllib.parse.urlencode({"data": dataBase64, "iv": iv})，
// 字段顺序固定为 data 在前、iv 在后。
func EncodeAuthBody(dataBase64, iv string) string {
	return EncodeFormFields([]Field{
		{Name: "data", Value: dataBase64},
		{Name: "iv", Value: iv},
	})
}
