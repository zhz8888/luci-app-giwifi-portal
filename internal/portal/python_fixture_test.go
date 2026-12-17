package portal

import "testing"

// 本文件直接复用 Python 端到端测试 test_openwrt_auth.py 的 FIELDS 夹具页面
// （testdata/login_page_python_fixture.html，由脚本原样导出），验证 Go 解析与
// 表单构造在该夹具上的结果与 Python 参考实现完全一致。
const pythonFixturePage = "testdata/login_page_python_fixture.html"

// pythonFixturePlainRef 是 Python 参考实现在该夹具上的明文结果
// （账号 13800001111、密码 S3cret@Pass、本机 MAC aa:bb:cc:dd:ee:01）。
const pythonFixturePlainRef = "nasName=LITBAS1&nasIp=&userIp=10.50.240.101&userMac=aa%3Abb%3Acc%3Add%3Aee%3A01&ssid=&apMac=&pid=23&vlan=&sign=WKGHRyOs4ZDeDKFxNTZMBVDq5PBScgUYQmG0AQFcPBzN%252FILxKvukDnWOOQcoYFzFninNdme8f9X0bJemG3%252F5%252Fw%253D%253D&iv=2b1df7114d9ea781&redirectUrl=http%3A%2F%2F1.2.3.4&portalTemplateId=23&account_type=&name=13800001111&password=S3cret%40Pass"

// TestPythonEndToEndFixture 验证真实登录页夹具的端到端解析与表单结果。
func TestPythonEndToEndFixture(t *testing.T) {
	page := mustLoadFixture(t, pythonFixturePage)
	inputs, textCred, pwdCred, iv, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	if textCred != "name" || pwdCred != "password" {
		t.Fatalf("textCred=%q pwdCred=%q", textCred, pwdCred)
	}
	if iv != refIV {
		t.Fatalf("iv=%q, want %q", iv, refIV)
	}
	if len(inputs) != 16 {
		t.Fatalf("expected 16 inputs, got %d", len(inputs))
	}
	plain := BuildFormPlaintext(inputs, textCred, pwdCred, "13800001111", "S3cret@Pass", "aa:bb:cc:dd:ee:01", "")
	if plain != pythonFixturePlainRef {
		t.Fatalf("plaintext mismatch\n got=%s\nwant=%s", plain, pythonFixturePlainRef)
	}
	if fields := ParseLoginFields(page); fields["sign"] != refRawSign || fields["userIp"] != "10.50.240.101" {
		t.Fatalf("ParseLoginFields mismatch: sign=%q userIp=%q", fields["sign"], fields["userIp"])
	}
}
