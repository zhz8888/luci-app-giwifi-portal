package portal

import (
	"reflect"
	"strings"
	"testing"
)

// 本文件是「与 Python 参考实现的差分测试」：testdata/diff/ 下的每个页面都由
// Python 版 _parse_login_form / _parse_login_page 解析后固化期望值，Go 实现
// 必须给出完全相同的结果（含报错场景）。页面覆盖大小写、单双引号、无引号、
// cryptoEncode 选择器、重复字段、checked、注释/script、多表单、自闭合、
// 重复属性、缺 iv、iv 长度异常、文本中的 '<'、属性里的 '<input>'、字符引用等边界。

// diffExpect 是一个页面的参考解析结果；err 非空表示参考实现也解析失败。
type diffExpect struct {
	page   string
	err    bool
	inputs []Input
	text   string
	pwd    string
	iv     string
	first  map[string]string
}

// diffExpects 保存登录表单差分测试的期望用例表。
var diffExpects = []diffExpect{
	{
		page: "testdata/diff/p01_basic.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "hidden", Checked: false},
			{Name: "u", Value: "", Type: "text", Checked: false},
			{Name: "p", Value: "", Type: "password", Checked: false},
		},
		text: "u",
		pwd:  "p",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"u":  "",
			"p":  "",
		},
	},
	{
		page: "testdata/diff/p02_upper.html",
		err:  true, // Python: iv 长度异常: 0
	},
	{
		page: "testdata/diff/p03_single_quotes.html",
		err:  true, // Python: 未找到登录表单 #frmLogin
	},
	{
		page: "testdata/diff/p04_unquoted.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "u", Value: "", Type: "number", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"u":  "",
		},
	},
	{
		page: "testdata/diff/p05_cryptoencode.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "x", Value: "", Type: "tel", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"x":  "",
		},
	},
	{
		page: "testdata/diff/p06_cryptoencode_single.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "y", Value: "", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"y":  "",
		},
	},
	{
		page: "testdata/diff/p07_dup_names.html",
		inputs: []Input{
			{Name: "dup", Value: "a", Type: "text", Checked: false},
			{Name: "dup", Value: "b", Type: "text", Checked: false},
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "iv", Value: "fedcba9876543210", Type: "text", Checked: false},
		},
		text: "dup",
		pwd:  "",
		iv:   "fedcba9876543210",
		first: map[string]string{
			"dup": "a",
			"iv":  "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p08_checked.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "c1", Value: "1", Type: "checkbox", Checked: true},
			{Name: "r1", Value: "2", Type: "radio", Checked: false},
			{Name: "c2", Value: "", Type: "checkbox", Checked: true},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"c1": "1",
			"r1": "2",
			"c2": "",
		},
	},
	{
		page: "testdata/diff/p09_buttons.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "s", Value: "go", Type: "submit", Checked: false},
			{Name: "b", Value: "b", Type: "button", Checked: false},
			{Name: "r", Value: "", Type: "reset", Checked: false},
			{Name: "i", Value: "", Type: "image", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"s":  "go",
			"b":  "b",
			"r":  "",
			"i":  "",
		},
	},
	{
		page: "testdata/diff/p10_noname.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "d", Value: "v", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"d":  "v",
		},
	},
	{
		page: "testdata/diff/p11_comment.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p12_script.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p13_multiline.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "u", Value: "", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"u":  "",
		},
	},
	{
		page: "testdata/diff/p14_attr_after_id.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p15_two_forms.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0000000000000000",
		},
	},
	{
		page: "testdata/diff/p16_selfclose.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p17_no_iv.html",
		err:  true, // Python: iv 长度异常: 0
	},
	{
		page: "testdata/diff/p18_short_iv.html",
		err:  true, // Python: iv 长度异常: 5
	},
	{
		page: "testdata/diff/p19_nbsp.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "u", Value: "a&b", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"u":  "a&b",
		},
	},
	{
		page: "testdata/diff/p20_gt_in_value.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "u", Value: "a>b", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"u":  "a>b",
		},
	},
	{
		page: "testdata/diff/p21_dup_attrs.html",
		inputs: []Input{
			{Name: "iv", Value: "ffffffffffffffff", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "ffffffffffffffff",
		first: map[string]string{
			"iv": "ffffffffffffffff",
		},
	},
	{
		page: "testdata/diff/p22_upper_iv_name.html",
		err:  true, // Python: iv 长度异常: 0
	},
	{
		page: "testdata/diff/p23_doctype.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p24_cryptoencode_bad.html",
		err:  true, // Python: 未找到登录表单 #notexist
	},
	{
		page: "testdata/diff/p25_newline_attr.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p26_text_lt.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "u", Value: "v", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"u":  "v",
		},
	},
	{
		page: "testdata/diff/p27_entity_attr.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "u", Value: "a&b/c", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"u":  "a&b/c",
		},
	},
	{
		page: "testdata/diff/p28_nested_form.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"u":  "",
		},
	},
	{
		page: "testdata/diff/p29_input_in_attr.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p30_comment_unclosed.html",
		err:  true, // Python: 未找到登录表单 #frmLogin
	},
	{
		page: "testdata/diff/p31_script_upper.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p32_script_noend.html",
		err:  true, // Python: 未找到登录表单 #frmLogin
	},
	{
		page: "testdata/diff/p33_iv_attr_order.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
		},
	},
	{
		page: "testdata/diff/p34_checked_value.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "c", Value: "0", Type: "checkbox", Checked: true},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"c":  "0",
		},
	},
	{
		page: "testdata/diff/p35_type_default.html",
		inputs: []Input{
			{Name: "iv", Value: "0123456789abcdef", Type: "text", Checked: false},
			{Name: "u", Value: "x", Type: "text", Checked: false},
		},
		text: "iv",
		pwd:  "",
		iv:   "0123456789abcdef",
		first: map[string]string{
			"iv": "0123456789abcdef",
			"u":  "x",
		},
	},
}

// TestParseLoginFormDifferential 验证解析登录表单Differential相关行为。
func TestParseLoginFormDifferential(t *testing.T) {
	for _, want := range diffExpects {
		t.Run(strings.TrimSuffix(strings.TrimPrefix(want.page, "testdata/diff/"), ".html"), func(t *testing.T) {
			page := mustLoadFixture(t, want.page)
			inputs, textCred, pwdCred, iv, err := ParseLoginForm(page)
			if want.err {
				if err == nil {
					t.Fatalf("Python reference failed to parse this page but Go succeeded: inputs=%v iv=%q", inputs, iv)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseLoginForm: %v", err)
			}
			compareInputs(t, inputs, want.inputs)
			if textCred != want.text || pwdCred != want.pwd || iv != want.iv {
				t.Fatalf("textCred=%q pwdCred=%q iv=%q, want %q/%q/%q", textCred, pwdCred, iv, want.text, want.pwd, want.iv)
			}
			if fields := ParseLoginFields(page); !reflect.DeepEqual(fields, want.first) {
				t.Fatalf("ParseLoginFields mismatch\n got=%v\nwant=%v", fields, want.first)
			}
		})
	}
}
