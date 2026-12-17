package portal

import "html"

// unescapeAttr 反转义 HTML 属性值中的字符引用（如 value="a&amp;b" -> "a&b"）。
//
// 这里直接复用标准库 html.UnescapeString，而不是自建实体表：它的命名实体、
// 无分号引用、数字引用（十进制/十六进制）与未知引用保留等行为，与参考实现
// Python html.parser 使用的 html.unescape 一致。已用 27 条夹具逐条比对，
// 唯一已知差异是 Python 会把非字符码点（如 U+10FFFF）解码为空串，而 Go 保留
// 该码点；真实登录页不会出现这类码点，故不再额外补偿。
//
// 只处理属性值；标签名与属性名不做反转义（与 html.parser 一致）。
func unescapeAttr(s string) string {
	return html.UnescapeString(s)
}
