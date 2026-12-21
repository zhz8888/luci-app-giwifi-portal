package portal

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// cryptoEncodeRe 匹配 Portal 登录页里 cryptoEncode($("#xxx").serialize()) 的
// 表单 id，用于在 Portal 改版（表单 id 不是 frmLogin）时仍能定位登录表单。
var cryptoEncodeRe = regexp.MustCompile(
	`(?i)cryptoEncode\s*\(\s*\$\(\s*["']#(\w+)["']\s*\)\s*\.serialize\(\)\s*\)`)

// defaultFormID 是 cryptoEncode 匹配失败时的回退表单 id。
const defaultFormID = "frmLogin"

// defaultFormRe 预编译回退表单的正则（常见路径无需每次重新编译）。
var defaultFormRe = compileFormRe(defaultFormID)

// compileFormRe 生成与参考实现一致的登录表单匹配正则：
// <form ... id="formID" ...>...</form>，大小写不敏感、允许跨行。
func compileFormRe(formID string) *regexp.Regexp {
	return regexp.MustCompile(fmt.Sprintf(`(?is)<form[^>]*id="%s"[^>]*>.*?</form>`,
		regexp.QuoteMeta(formID)))
}

// Input 是登录表单中的一个 <input> 字段。
// Type 已小写（缺省为 text）；Checked 表示存在 checked 属性（不论取值）。
type Input struct {
	Name    string
	Value   string
	Type    string
	Checked bool
}

// isSpaceByte 判断是否为 HTML 的空白字符（与 Python html.parser 的 \s 对齐）。
func isSpaceByte(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\f', '\v':
		return true
	}
	return false
}

// lowerASCII 把 ASCII 大写字转小写字，其余字节原样返回。
func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// matchFoldASCII 判断 s 是否以 sub 开头（仅 ASCII 大小写不敏感）。
func matchFoldASCII(s, sub string) bool {
	if len(s) < len(sub) {
		return false
	}
	for i := 0; i < len(sub); i++ {
		if lowerASCII(s[i]) != lowerASCII(sub[i]) {
			return false
		}
	}
	return true
}

// indexFoldASCII 返回 s 中从 from 开始、子串 sub（ASCII 大小写不敏感）首次出现的下标。
func indexFoldASCII(s, sub string, from int) int {
	if from < 0 {
		from = 0
	}
	last := len(s) - len(sub)
	for i := from; i <= last; i++ {
		if matchFoldASCII(s[i:], sub) {
			return i
		}
	}
	return -1
}

// parseAttrs 从 i 开始解析一个开始标签的属性表，直到遇到 '>' 或输入结束。
// 返回属性表（属性名统一小写；同名属性后者覆盖前者，与 Python HTMLParser
// 收集后用字典推导式的行为一致）和下一个待扫描位置。
//
// 支持与 Python html.parser 对齐的写法：双引号/单引号/无引号值、无值属性
// （存在但值为空串）、多余空白、自闭合斜杠。畸形输入（未闭合引号、孤立 =、
// 标签未闭合到页尾）只会让解析提前结束，不会 panic，也不会无限循环。
func parseAttrs(s string, i int) (map[string]string, int) {
	attrs := make(map[string]string, 8)
	n := len(s)
	for i < n {
		for i < n && isSpaceByte(s[i]) {
			i++
		}
		if i >= n {
			return attrs, n
		}
		switch s[i] {
		case '>':
			return attrs, i + 1
		case '/':
			i++
			continue
		}
		start := i
		for i < n {
			c := s[i]
			if isSpaceByte(c) || c == '=' || c == '>' || c == '/' {
				break
			}
			i++
		}
		if i == start {
			i++
			continue
		}
		name := strings.ToLower(s[start:i])
		j := i
		for j < n && isSpaceByte(s[j]) {
			j++
		}
		value := ""
		if j < n && s[j] == '=' {
			j++
			for j < n && isSpaceByte(s[j]) {
				j++
			}
			if j >= n {
				attrs[name] = value
				return attrs, n
			}
			switch s[j] {
			case '"', '\'':
				quote := s[j]
				j++
				vstart := j
				for j < n && s[j] != quote {
					j++
				}
				value = s[vstart:j]
				if j < n {
					j++
				}
			default:
				vstart := j
				for j < n && !isSpaceByte(s[j]) && s[j] != '>' {
					j++
				}
				value = s[vstart:j]
			}
			i = j
		}
		// 属性值中的字符引用按 Python html.parser 的行为反转义
		// （如 value="a&amp;b" -> "a&b"）。
		attrs[name] = unescapeAttr(value)
	}
	return attrs, n
}

// skipRawText 从 from 开始寻找 tag 的合法结束标签（</tag 后必须为空白、'/' 或 '>'），返回其后的位置。
// 仅前缀相似的 </scriptx> / </scripting> 不结束原始文本；找不到合法结束标签时返回页尾。
// 用于跳过 script/style 这类 raw text 元素内部的内容——参考实现基于 html.parser。
func skipRawText(page string, from int, tag string) int {
	needle := "</" + tag
	for search := from; ; {
		idx := indexFoldASCII(page, needle, search)
		if idx < 0 {
			return len(page)
		}
		after := idx + len(needle)
		if after < len(page) {
			c := page[after]
			if isSpaceByte(c) || c == '>' || c == '/' {
				gt := strings.IndexByte(page[after:], '>')
				if gt < 0 {
					return len(page)
				}
				return after + gt + 1
			}
		}
		search = idx + 1
	}
}

// scanInputs 扫描 page 中所有 <input ...> 开始标签，按出现顺序返回带 name 的
// 字段；name 为空或缺省的 input 被跳过（与参考实现一致）。
//
// 与 Python html.parser 对齐：注释、<!DOCTYPE> 声明、script/style 内容里的
// <input> 不算字段；其他标签（含属性值里的 "<"）整体跳过，不会误判。
// 字段数超过 MaxInputs 返回 ErrTooManyInputs。
func scanInputs(page string) ([]Input, error) {
	inputs := make([]Input, 0, 16)
	n := len(page)
	i := 0
	for i < n {
		idx := strings.IndexByte(page[i:], '<')
		if idx < 0 {
			return inputs, nil
		}
		i += idx
		rest := page[i:]
		switch {
		case strings.HasPrefix(rest, "<!--"):
			end := strings.Index(rest[4:], "-->")
			if end < 0 {
				return inputs, nil
			}
			i += 4 + end + 3
			continue
		case strings.HasPrefix(rest, "<!"), strings.HasPrefix(rest, "<?"):
			gt := strings.IndexByte(rest, '>')
			if gt < 0 {
				return inputs, nil
			}
			i += gt + 1
			continue
		case !isTagStart(rest):
			// 普通文本里的 '<'（如 value 之外的 a < b）：跳过该字符继续扫描。
			i++
			continue
		}
		if matchFoldASCII(rest, "<script") && tagBoundary(rest, len("<script")) {
			i = skipRawText(page, i+len("<script"), "script")
			continue
		}
		if matchFoldASCII(rest, "<style") && tagBoundary(rest, len("<style")) {
			i = skipRawText(page, i+len("<style"), "style")
			continue
		}
		if matchFoldASCII(rest, "<input") && tagBoundary(rest, len("<input")) {
			attrs, next := parseAttrs(page, i+len("<input"))
			i = next
			name, hasName := attrs["name"]
			if !hasName || name == "" {
				continue
			}
			typ, hasType := attrs["type"]
			if !hasType {
				typ = "text"
			}
			value, _ := attrs["value"]
			_, checked := attrs["checked"]
			inputs = append(inputs, Input{
				Name:    name,
				Value:   value,
				Type:    strings.ToLower(typ),
				Checked: checked,
			})
			if len(inputs) > MaxInputs {
				return nil, ErrTooManyInputs
			}
			continue
		}
		// 其他标签：整体跳过（parseAttrs 会跳过带引号的属性值，避免把属性值里的
		// "<input>" 当成真实字段），若标签未闭合则结束扫描。
		_, next := parseAttrs(page, i+1)
		if next <= i+1 {
			return inputs, nil
		}
		i = next
	}
	return inputs, nil
}

// isTagStart 判断 '<' 之后是否为合法标签起始字符（ASCII 字母）。
func isTagStart(s string) bool {
	if len(s) < 2 {
		return false
	}
	c := s[1]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// tagBoundary 判断标签名之后是否为合法边界（空白、'>' 或 '/'）。
func tagBoundary(s string, nameLen int) bool {
	if len(s) <= nameLen {
		return true
	}
	c := s[nameLen]
	return isSpaceByte(c) || c == '>' || c == '/'
}

// normalizePage 把页面规范化为合法 UTF-8（无效字节替换为 U+FFFD），
// 与 Python 侧 body.decode("utf-8", "replace") 对齐，并做长度上限检查。
func normalizePage(page string) (string, error) {
	if len(page) > MaxPageBytes {
		return "", ErrPageTooLarge
	}
	if utf8.ValidString(page) {
		return page, nil
	}
	return strings.ToValidUTF8(page, "�"), nil
}

// ParseLoginFields 解析整页所有 <input>，每个 name 只保留首次出现的 value
// （与 Python 侧 mode=first 一致），用于抓取登录页隐藏字段（sign/userIp 等）。
// 页面超过 MaxPageBytes 或字段过多时返回空 map（不 panic）；需要区分错误请用
// ParseLoginFieldsChecked。
func ParseLoginFields(page string) map[string]string {
	fields, err := ParseLoginFieldsChecked(page)
	if err != nil {
		return map[string]string{}
	}
	return fields
}

// ParseLoginFieldsChecked 是 ParseLoginFields 的带错误版本。
func ParseLoginFieldsChecked(page string) (map[string]string, error) {
	norm, err := normalizePage(page)
	if err != nil {
		return nil, err
	}
	inputs, err := scanInputs(norm)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]string, len(inputs))
	for _, in := range inputs {
		if _, ok := fields[in.Name]; !ok {
			fields[in.Name] = in.Value
		}
	}
	return fields, nil
}

// ParseLoginForm 从登录页 HTML 解析登录表单：
//
//	inputs   按出现顺序的字段列表（保留 name/value/type/checked）
//	textCred 账号输入框的 name（首个 type 为 text/tel/email/number 的字段）
//	pwdCred  密码输入框的 name（首个 type 为 password 的字段）
//	iv       AES IV（16 字节），取 inputs 中名为 iv 的最后一次出现
//
// 表单 id 优先取 cryptoEncode($("#id").serialize()) 中的 id，匹配失败回退
// frmLogin。找不到表单返回 ErrFormNotFound，iv 缺失或长度不为 16 返回
// ErrInvalidFormIV，页面超限返回 ErrPageTooLarge。
func ParseLoginForm(page string) (inputs []Input, textCred, pwdCred, iv string, err error) {
	norm, err := normalizePage(page)
	if err != nil {
		return nil, "", "", "", err
	}
	formID := defaultFormID
	if m := cryptoEncodeRe.FindStringSubmatch(norm); m != nil {
		formID = m[1]
	}
	formRe := defaultFormRe
	if formID != defaultFormID {
		formRe = compileFormRe(formID)
	}
	form := formRe.FindString(norm)
	if form == "" {
		return nil, "", "", "", fmt.Errorf("%w: #%s", ErrFormNotFound, formID)
	}
	inputs, err = scanInputs(form)
	if err != nil {
		return nil, "", "", "", err
	}
	for _, in := range inputs {
		switch {
		case in.Type == "password" && pwdCred == "":
			pwdCred = in.Name
		case (in.Type == "text" || in.Type == "tel" || in.Type == "email" || in.Type == "number") && textCred == "":
			textCred = in.Name
		}
	}
	for _, in := range inputs {
		if in.Name == "iv" {
			iv = in.Value
		}
	}
	if len(iv) != 16 {
		return nil, "", "", "", fmt.Errorf("%w: got %d bytes", ErrInvalidFormIV, len(iv))
	}
	return inputs, textCred, pwdCred, iv, nil
}
