package portal

// 本文件中的期望值全部由 Python 参考实现现场生成后固化：
//   - giwifi-portal 旧脚本的 aes_cbc_encrypt / encode_uri_component / _parse_login_form
//   - test/test_openwrt_auth.py 的 FIELDS 夹具与 IV/RAW_SIGN
//   - urllib.parse.urlencode / quote_plus 的表单编码结果
// 这样 Go 实现是与旧版逐字节对照，而不是自我循环验证。

const (
	// refIV 与 Python 测试夹具 IV 相同（16 字节）。
	refIV = "2b1df7114d9ea781"
	// refRawSign 与 Python 测试夹具 RAW_SIGN 相同（已含 %2F 等编码字符）。
	refRawSign = "WKGHRyOs4ZDeDKFxNTZMBVDq5PBScgUYQmG0AQFcPBzN%2FILxKvukDnWOOQcoYFzFninNdme8f9X0bJemG3%2F5%2Fw%3D%3D"
)

// aesVector 是一条 AES-128-CBC + ZeroPadding 参考向量。
type aesVector struct {
	name string
	key  []byte
	iv   []byte
	data []byte
	want []byte
}

// aesRefVectors 由 Python 参考实现 aes_cbc_encrypt 生成（含 NIST SP 800-38A CBC 向量）。
var aesRefVectors = []aesVector{
	{
		name: "empty",
		key:  WebAESKey,
		iv:   []byte(refIV),
		data: []byte{},
		want: hexBytes(""),
	},
	{
		name: "zero_block_16",
		key:  WebAESKey,
		iv:   []byte(refIV),
		data: make([]byte, 16),
		want: hexBytes("c3d8d294850f1b04fdc08ba671aeecf2"),
	},
	{
		name: "full_ascii_block_16",
		key:  WebAESKey,
		iv:   []byte(refIV),
		data: []byte("0123456789abcdef"),
		want: hexBytes("bbf643bcad3a61d7540ffce82a71bb25"),
	},
	{
		name: "short_hello",
		key:  WebAESKey,
		iv:   []byte(refIV),
		data: []byte("hello"),
		want: hexBytes("002ed9b34351236b6bdc52b1a5542173"),
	},
	{
		name: "diff_iv",
		key:  WebAESKey,
		iv:   hexBytes("0f0e0d0c0b0a09080706050403020100"),
		data: []byte("portal-short"),
		want: hexBytes("ee67c9cba5972277bb28ff5e96bd86d1"),
	},
	{
		name: "nist_sp800_38a_cbc",
		key:  hexBytes("2b7e151628aed2a6abf7158809cf4f3c"),
		iv:   hexBytes("000102030405060708090a0b0c0d0e0f"),
		data: hexBytes("6bc1bee22e409f96e93d7e117393172aae2d8a571e03ac9c9eb76fac45af8e5130c81c46a35ce411e5fbc1191a0a52eff69f2445df4f9b17ad2b417be66c3710"),
		want: hexBytes("7649abac8119b246cee98e9b12e9197d5086cb9b507219ee95db113a917678b273bed6b8e3c1743b7116e69e222295163ff1caa1681fac09120eca307586e1a7"),
	},
}

// aes500BData 是 500 字节明文（i*37+11 mod 256），aes500BWant 是其参考密文。
var aes500BData = genBytes500()

// aes500BWantHex 是 500 字节 AES 参考向量的期望十六进制串。
const aes500BWantHex = "08d289324c6ddc38458a6e791b19867116bd1523bad201a31bb7a2e0c736aa7bb01a14e86b34675a3457c95c8434d9b59488086a207a39e5effec1f4e16554d9d59b3796fc26e8c07b3a366bb10cbfd27221c6b282090d4cd37750c6e16e6a8172529666486409c02e2eb784caa55688a58c9ccb667b49dfa12c520e1a84af9948ec7d4a3cce32da19626c83e61ec0c8b7222518c02e24330b14b57ea33571a005e4957423dd263bfd8dd5095582397fb3ec779a26dd9651f92a44db18d193dcc5d0d81ed26b7383c903d61d6b08387d57c7cde678dfebba5fc2c43a19c42e787054e10858857390e8be32675a7657083eaf5ce1e293c87f93d2aaab385a31bc78706e7d339ba4a9a65a15dea75021f8f3355c1d2e74830ef466ec079a735ecb2df4db364e53af81603ad3e1ad7f9d610aff2d3b7b998e85eec58298622469bef597f732e589b420ceff4f4e515d8d6429fed430348df445d9aa7582476d0da1b764b78a49496cc3fcc215f74091f7ca037d3b98deb711071b72acb4b9f2c5ecabd237449ffbaa870c7befc9c84f097ce7e88e8e47174d72f2d0962de38dc0fb778359b92bf0645d2e3ff61e56493af32556d9ee8adf90753a561e081279d9d2520e8fb81d6883855216494f9f58e2d6daca04609f7e0dc0d837ba65dd948799bc5ca98e90046d6af86c226b81e5bb281d531a8ec989659479fcece4c9307bf0"

// uriRefCase 是 encodeURIComponent / quote_plus 的参考用例。
type uriRefCase struct {
	in  string
	uri string // JS encodeURIComponent 结果
	qs  string // Python quote_plus(safe="") 结果
}

// uriRefCases 是 URI 编码等价的参考用例表。
var uriRefCases = []uriRefCase{
	{
		in:  "",
		uri: "",
		qs:  "",
	},
	{
		in:  "AZaz09-_.!~*'()",
		uri: "AZaz09-_.!~*'()",
		qs:  "AZaz09-_.%21~%2A%27%28%29",
	},
	{
		in:  "a b+c",
		uri: "a%20b%2Bc",
		qs:  "a+b%2Bc",
	},
	{
		in:  "中文测试",
		uri: "%E4%B8%AD%E6%96%87%E6%B5%8B%E8%AF%95",
		qs:  "%E4%B8%AD%E6%96%87%E6%B5%8B%E8%AF%95",
	},
	{
		in:  "空间 空格",
		uri: "%E7%A9%BA%E9%97%B4%20%E7%A9%BA%E6%A0%BC",
		qs:  "%E7%A9%BA%E9%97%B4+%E7%A9%BA%E6%A0%BC",
	},
	{
		in:  "\"引号'与<>&=?#/%;,:@$[]{}|\\^`",
		uri: "%22%E5%BC%95%E5%8F%B7'%E4%B8%8E%3C%3E%26%3D%3F%23%2F%25%3B%2C%3A%40%24%5B%5D%7B%7D%7C%5C%5E%60",
		qs:  "%22%E5%BC%95%E5%8F%B7%27%E4%B8%8E%3C%3E%26%3D%3F%23%2F%25%3B%2C%3A%40%24%5B%5D%7B%7D%7C%5C%5E%60",
	},
	{
		in:  "😀🚀 emoji",
		uri: "%F0%9F%98%80%F0%9F%9A%80%20emoji",
		qs:  "%F0%9F%98%80%F0%9F%9A%80+emoji",
	},
	{
		in:  "line\nbreak\ttab",
		uri: "line%0Abreak%09tab",
		qs:  "line%0Abreak%09tab",
	},
	{
		in:  "100%2Fdone",
		uri: "100%252Fdone",
		qs:  "100%252Fdone",
	},
	{
		in:  "/gportal/web/authLogin?x=1",
		uri: "%2Fgportal%2Fweb%2FauthLogin%3Fx%3D1",
		qs:  "%2Fgportal%2Fweb%2FauthLogin%3Fx%3D1",
	},
	{
		in:  "a=b&c=d",
		uri: "a%3Db%26c%3Dd",
		qs:  "a%3Db%26c%3Dd",
	},
	{
		in:  "~!*()'",
		uri: "~!*()'",
		qs:  "~%21%2A%28%29%27",
	},
}

// formEncodeRefCases 是 Python urllib.parse.urlencode 的参考结果。
var formEncodeRefCases = []struct {
	name   string
	fields []Field
	want   string
}{
	{
		name: "mixed_fields",
		fields: []Field{
			{Name: "data", Value: "a+b/c=="},
			{Name: "iv", Value: refIV},
			{Name: "sign", Value: "x y/中文&?=+%"},
			{Name: "empty", Value: ""},
			{Name: "star", Value: "!*'()~_.-"},
			{Name: "emoji", Value: "😀"},
		},
		want: "data=a%2Bb%2Fc%3D%3D&iv=2b1df7114d9ea781&sign=x+y%2F%E4%B8%AD%E6%96%87%26%3F%3D%2B%25&empty=&star=%21%2A%27%28%29~_.-&emoji=%F0%9F%98%80",
	},
	{
		name:   "single_sign",
		fields: []Field{{Name: "sign", Value: "a b/c?d&e=f+g%h~!*'()"}},
		want:   "sign=a+b%2Fc%3Fd%26e%3Df%2Bg%25h~%21%2A%27%28%29",
	},
	{
		name:   "empty_slice",
		fields: nil,
		want:   "",
	},
}

// authBodyRefWant 是 Python urlencode({"data": ..., "iv": ...}) 的参考结果。
const authBodyRefWant = "data=QUJD%2B%2F%3D%3D&iv=2b1df7114d9ea781"

// fixtureRef 是真实登录页夹具的 Python 解析结果。
type fixtureRef struct {
	page     string
	inputs   []Input
	textCred string
	pwdCred  string
	iv       string
	first    map[string]string
}

// loginPageRef 是参考实现的登录页夹具。
var loginPageRef = fixtureRef{
	page: "testdata/login_page.html",
	inputs: []Input{
		{Name: "nasName", Value: "LITBAS1", Type: "hidden", Checked: false},
		{Name: "nasIp", Value: "", Type: "hidden", Checked: false},
		{Name: "userIp", Value: "10.50.240.101", Type: "hidden", Checked: false},
		{Name: "userMac", Value: "", Type: "hidden", Checked: false},
		{Name: "ssid", Value: "", Type: "hidden", Checked: false},
		{Name: "apMac", Value: "", Type: "hidden", Checked: false},
		{Name: "pid", Value: "23", Type: "hidden", Checked: false},
		{Name: "vlan", Value: "", Type: "hidden", Checked: false},
		{Name: "sign", Value: "a1b2c3%2Fd4e5%2Bf6%3D%3D", Type: "hidden", Checked: false},
		{Name: "iv", Value: "2b1df7114d9ea781", Type: "hidden", Checked: false},
		{Name: "redirectUrl", Value: "http://1.2.3.4", Type: "hidden", Checked: false},
		{Name: "portalTemplateId", Value: "23", Type: "hidden", Checked: false},
		{Name: "account_type", Value: "", Type: "hidden", Checked: false},
		{Name: "name", Value: "", Type: "text", Checked: false},
		{Name: "password", Value: "", Type: "password", Checked: false},
		{Name: "remember", Value: "0", Type: "checkbox", Checked: false},
		{Name: "keep", Value: "1", Type: "checkbox", Checked: true},
		{Name: "go", Value: "登录", Type: "submit", Checked: false},
	},
	textCred: "name",
	pwdCred:  "password",
	iv:       "2b1df7114d9ea781",
	first: map[string]string{
		"nasName":          "LITBAS1",
		"nasIp":            "",
		"userIp":           "10.50.240.101",
		"userMac":          "",
		"ssid":             "",
		"apMac":            "",
		"pid":              "23",
		"vlan":             "",
		"sign":             "a1b2c3%2Fd4e5%2Bf6%3D%3D",
		"iv":               "2b1df7114d9ea781",
		"redirectUrl":      "http://1.2.3.4",
		"portalTemplateId": "23",
		"account_type":     "",
		"name":             "",
		"password":         "",
		"remember":         "0",
		"keep":             "1",
		"go":               "登录",
	},
}

// customPageRef 是自定义表单页面的参考夹具。
var customPageRef = fixtureRef{
	page: "testdata/login_page_custom.html",
	inputs: []Input{
		{Name: "iv", Value: "0123456789abcdef", Type: "hidden", Checked: false},
		{Name: "sign", Value: "p%2Fq", Type: "hidden", Checked: false},
		{Name: "userName", Value: "prefill", Type: "tel", Checked: false},
		{Name: "passWord", Value: "", Type: "password", Checked: false},
		{Name: "dup", Value: "first", Type: "text", Checked: false},
		{Name: "dup", Value: "second", Type: "text", Checked: false},
		{Name: "novalue", Value: "", Type: "checkbox", Checked: true},
		{Name: "selfclose", Value: "", Type: "text", Checked: false},
		{Name: "send", Value: "go", Type: "submit", Checked: false},
	},
	textCred: "userName",
	pwdCred:  "passWord",
	iv:       "0123456789abcdef",
	first: map[string]string{
		"iv":        "0123456789abcdef",
		"sign":      "p%2Fq",
		"userName":  "prefill",
		"passWord":  "",
		"dup":       "first",
		"novalue":   "",
		"selfclose": "",
		"send":      "go",
	},
}

// 表单明文的参考结果：账号 13800001111、密码 p@ss word/中文、本机 MAC 与换绑 MAC。
const (
	// refUsername 是参考夹具使用的账号名。
	refUsername = "13800001111"
	// refPassword 是参考夹具使用的密码。
	refPassword = "p@ss word/中文"
	// refLocalMAC 是参考夹具使用的本地 MAC 地址。
	refLocalMAC = "aa:bb:cc:11:22:33"
	// refBindMAC 是参考夹具使用的绑定 MAC 地址。
	refBindMAC = "aa:bb:cc:dd:ee:ff"
	// loginPlainRef 是参考实现普通登录的明文表单期望。
	loginPlainRef = "nasName=LITBAS1&nasIp=&userIp=10.50.240.101&userMac=aa%3Abb%3Acc%3A11%3A22%3A33&ssid=&apMac=&pid=23&vlan=&sign=a1b2c3%252Fd4e5%252Bf6%253D%253D&iv=2b1df7114d9ea781&redirectUrl=http%3A%2F%2F1.2.3.4&portalTemplateId=23&account_type=&name=13800001111&password=p%40ss%20word%2F%E4%B8%AD%E6%96%87&keep=1"
	// loginDataRef 是参考实现普通登录加密后的 data 期望。
	loginDataRef = "BQmChAZzBicHbXqemOpxFXnETAA2AW12yS8VPo3XcK9hvTFOWTbb/I3tTE02nckdL5Pr2wiqevV/k4Zti+Drla1LGn3LuZHDJKLgBh0TeGvqn7ImeUctNczYF/p3+uwV1ESJuNquSwrbfYlK6TZEJJEd4GppWF0RcnUcifLp/bciCZhw4LdqWCA5yuC84tKH0gqT4Wgl4YcqJo54bJwlYuOlMUD0woFOVh7PRaL7OlNwz94F+SMJAMBHDFRdLQDsTnTq0A3bOKPZRQnN3vlvo/enrSnjKa30ggPm5XQHI4KfLkorM2J5ot2uqXhloHA5OF5eu+bF27h0V1bnOGOoKHty5xoYJwc848yF+FCBQ2CnwYUaW45GJ/ZB7xH2/uJMcUm+V4Pa8r+cdm2E+GEhxA=="
	// bindPlainRef 是参考实现换绑请求的明文表单期望。
	bindPlainRef = "nasName=LITBAS1&nasIp=&userIp=10.50.240.101&userMac=aa%3Abb%3Acc%3Add%3Aee%3Aff&ssid=&apMac=&pid=23&vlan=&sign=a1b2c3%252Fd4e5%252Bf6%253D%253D&iv=2b1df7114d9ea781&redirectUrl=http%3A%2F%2F1.2.3.4&portalTemplateId=23&account_type=&name=13800001111&password=p%40ss%20word%2F%E4%B8%AD%E6%96%87&keep=1"
	// bindDataRef 是参考实现换绑请求加密后的 data 期望。
	bindDataRef = "BQmChAZzBicHbXqemOpxFXnETAA2AW12yS8VPo3XcK9hvTFOWTbb/I3tTE02nckdL5Pr2wiqevV/k4Zti+Drlev5RKP0r2kAcJHQrJ0GZSpo7j6KlwTcjjzww5cDlo6uvyY7Ls3BibVNTjLeT0z17qh7Od1rgqq75eNDI4+kzwMa0/Jj7ky+Z1edgvz+p22Z4w/JrYElZiUKt2EVmPbt3EeTPUwIOzIYKw23yN+3ikUUVzSn0pY1DCiehnXQTKGOxUuWUeBbU5oKfA+w4XD6YLF4B7S9G/Zzj4QOHPdsN2WcYbLr0XfL4j0BKC5yrYlShMhbiRQiWJtqHlSoyoPSQPHI9hd806Cz2Lia+3quHHRtq67nSjShjj0qSb4Sem7QsHmikqfQajoAu94HO8Ibhg=="
	// customPlainRef 是参考实现自定义页面的明文表单期望。
	customPlainRef = "iv=0123456789abcdef&sign=p%252Fq&userName=u%20ser&passWord=pw&dup=first&dup=second&novalue=&selfclose="
	// customDataRef 是参考实现自定义页面的加密 data 期望。
	customDataRef = "1ak/Wc+z/vDo5/V6FJoblaJkqmlqxd/t4aZsviU5HhYoX9hQZOiOjG8tbeJ5Ea35khxGt3m43CfberXrz4+djYBHgEkdfXV7m/QWUItK0rLxHML0BfTpGjtVcpZayglXLfaPJB34CYoIlSHu9Prd1g=="
)

// UA 参考值来自参考实现 UA_PRESETS。
const (
	// uaWindowsRef 是参考夹具的 Windows 终端 UA。
	uaWindowsRef = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"
	// uaIPadRef 是参考夹具的 iPad 终端 UA。
	uaIPadRef = "Mozilla/5.0 (iPad; CPU OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1"
	// uaIPhoneRef 是参考夹具的 iPhone 终端 UA。
	uaIPhoneRef = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1"
	// uaAndroidRef 是参考夹具的 Android 终端 UA。
	uaAndroidRef = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Mobile Safari/537.36"
)
