package portal

import (
	"encoding/base64"
	"strings"
)

// BuildFormPlaintext 按登录表单字段顺序构造待加密的明文（jQuery serialize 的等价实现）：
//
//   - 跳过 type 为 button/submit/reset/image 的字段
//   - checkbox/radio 未勾选时跳过
//   - name == pwdCred 的字段用 password 覆盖
//   - name == textCred 的字段用 username 覆盖
//   - name == "userMac" 的字段：userMAC 非空时用它（reBindMac 需传 Portal 返回的 bindmac），
//     否则用 localMAC（authLogin 模拟浏览器本机 MAC）
//   - 其余字段沿用页面中的原值
//
// 每个字段编码为 name=EncodeURIComponent(value)，并用 & 连接。注意 sign 等字段的
// 原始值中已含 %2F 时会被再次编码为 %252F（与旧版观测一致的双重编码）。
// 密码只出现在返回值里，不会被记录到日志。
func BuildFormPlaintext(inputs []Input, textCred, pwdCred, username, password, localMAC, userMAC string) string {
	var b strings.Builder
	b.Grow(len(inputs) * 16)
	first := true
	for _, in := range inputs {
		switch in.Type {
		case "button", "submit", "reset", "image":
			continue
		case "checkbox", "radio":
			if !in.Checked {
				continue
			}
		}
		var val string
		switch in.Name {
		case pwdCred:
			val = password
		case textCred:
			val = username
		case "userMac":
			if userMAC != "" {
				val = userMAC
			} else {
				val = localMAC
			}
		default:
			val = in.Value
		}
		if !first {
			b.WriteByte('&')
		}
		first = false
		b.WriteString(in.Name)
		b.WriteByte('=')
		b.WriteString(EncodeURIComponent(val))
	}
	return b.String()
}

// EncryptForm 构造并加密登录/换绑表单，返回 base64 后的 data 值：
//
//	base64.StdEncoding(EncryptCBC([]byte(plaintext), WebAESKey, []byte(iv)))
//
// iv 必须是 16 字节字符串，否则返回 ErrInvalidIVLength。
func EncryptForm(inputs []Input, textCred, pwdCred, username, password, localMAC, userMAC, iv string) (string, error) {
	if len(iv) != 16 {
		return "", ErrInvalidIVLength
	}
	plaintext := BuildFormPlaintext(inputs, textCred, pwdCred, username, password, localMAC, userMAC)
	enc, err := EncryptWeb([]byte(plaintext), []byte(iv))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(enc), nil
}
