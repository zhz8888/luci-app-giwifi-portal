package portal

import (
	"encoding/hex"
	"os"
	"testing"
)

// hexBytes 把十六进制字符串转成字节切片，解析失败直接让测试失败。
func hexBytes(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic("bad hex in test fixture: " + err.Error())
	}
	return b
}

// genBytes500 生成参考向量使用的 500 字节明文（i*37+11 mod 256）。
func genBytes500() []byte {
	b := make([]byte, 500)
	for i := range b {
		b[i] = byte((i*37 + 11) % 256)
	}
	return b
}

// mustLoadFixture 读取 testdata 下的登录页夹具。
func mustLoadFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(b)
}
