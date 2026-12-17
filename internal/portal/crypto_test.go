package portal

import (
	"bytes"
	"crypto/aes"
	"encoding/base64"
	"errors"
	"testing"
)

// TestEncryptCBCOfficialVectors 验证加密CBC 官方向量相关行为。
func TestEncryptCBCOfficialVectors(t *testing.T) {
	for _, v := range aesRefVectors {
		t.Run(v.name, func(t *testing.T) {
			got, err := EncryptCBC(v.data, v.key, v.iv)
			if err != nil {
				t.Fatalf("EncryptCBC error: %v", err)
			}
			if !bytes.Equal(got, v.want) {
				t.Fatalf("ciphertext mismatch\n got=%x\nwant=%x", got, v.want)
			}
		})
	}
}

// TestEncryptCBC500Bytes 验证加密CBC 500 字节相关行为。
func TestEncryptCBC500Bytes(t *testing.T) {
	got, err := EncryptCBC(aes500BData, WebAESKey, []byte(refIV))
	if err != nil {
		t.Fatalf("EncryptCBC error: %v", err)
	}
	if want := hexBytes(aes500BWantHex); !bytes.Equal(got, want) {
		t.Fatalf("500B ciphertext mismatch\n got=%x\nwant=%x", got, want)
	}
	if len(got) != 512 {
		t.Fatalf("zero padding must round up to 512 bytes, got %d", len(got))
	}
}

// TestEncryptCBCPaddingBoundaries 验证加密CBC 填充边界相关行为。
func TestEncryptCBCPaddingBoundaries(t *testing.T) {
	iv := []byte(refIV)
	for _, n := range []int{0, 1, 15, 16, 17, 31, 32, 33} {
		data := bytes.Repeat([]byte{'a'}, n)
		got, err := EncryptCBC(data, WebAESKey, iv)
		if err != nil {
			t.Fatalf("len=%d: %v", n, err)
		}
		wantLen := n
		if rem := n % aes.BlockSize; rem != 0 {
			wantLen = n + (aes.BlockSize - rem)
		}
		if len(got) != wantLen {
			t.Fatalf("len=%d: ciphertext %d bytes, want %d", n, len(got), wantLen)
		}
	}
}

// TestEncryptCBCDoesNotMutateInputs 验证加密CBC 不会修改输入相关行为。
func TestEncryptCBCDoesNotMutateInputs(t *testing.T) {
	data := []byte("0123456789abcde") // 15 字节，需要补 1 字节
	key := append([]byte(nil), WebAESKey...)
	iv := []byte(refIV)
	dataCopy := append([]byte(nil), data...)
	keyCopy := append([]byte(nil), key...)
	ivCopy := append([]byte(nil), iv...)
	if _, err := EncryptCBC(data, key, iv); err != nil {
		t.Fatalf("EncryptCBC error: %v", err)
	}
	if !bytes.Equal(data, dataCopy) || !bytes.Equal(key, keyCopy) || !bytes.Equal(iv, ivCopy) {
		t.Fatalf("EncryptCBC mutated its arguments")
	}
}

// TestEncryptCBCInvalidLengths 验证加密CBC 非法长度相关行为。
func TestEncryptCBCInvalidLengths(t *testing.T) {
	goodKey := []byte(refIV)
	goodIV := []byte(refIV)
	for _, n := range []int{0, 8, 15, 17, 24, 32} {
		bad := make([]byte, n)
		if _, err := EncryptCBC([]byte("x"), bad, goodIV); !errors.Is(err, ErrInvalidKeyLength) {
			t.Fatalf("key len=%d: err=%v, want ErrInvalidKeyLength", n, err)
		}
		if _, err := EncryptCBC([]byte("x"), goodKey, bad); !errors.Is(err, ErrInvalidIVLength) {
			t.Fatalf("iv len=%d: err=%v, want ErrInvalidIVLength", n, err)
		}
	}
}

// TestEncryptWebMatchesWebKey 验证加密Web 匹配Web 密钥相关行为。
func TestEncryptWebMatchesWebKey(t *testing.T) {
	data := []byte("name=13800001111&password=x")
	iv := []byte(refIV)
	got, err := EncryptWeb(data, iv)
	if err != nil {
		t.Fatalf("EncryptWeb error: %v", err)
	}
	want, err := EncryptCBC(data, WebAESKey, iv)
	if err != nil {
		t.Fatalf("EncryptCBC error: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("EncryptWeb != EncryptCBC with WebAESKey")
	}
	if _, err := EncryptWeb(data, []byte("short")); !errors.Is(err, ErrInvalidIVLength) {
		t.Fatalf("short iv: err=%v, want ErrInvalidIVLength", err)
	}
}

// TestWebAESKeyShape 验证Web AES密钥形状相关行为。
func TestWebAESKeyShape(t *testing.T) {
	if len(WebAESKey) != 16 {
		t.Fatalf("WebAESKey must be 16 bytes for AES-128, got %d", len(WebAESKey))
	}
	if bytes.Equal(WebAESKey, make([]byte, 16)) {
		t.Fatalf("WebAESKey must not be all zero")
	}
}

// TestEncryptFormReferenceData 验证加密表单参考数据相关行为。
func TestEncryptFormReferenceData(t *testing.T) {
	page := mustLoadFixture(t, loginPageRef.page)
	inputs, textCred, pwdCred, iv, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	data, err := EncryptForm(inputs, textCred, pwdCred, refUsername, refPassword, refLocalMAC, "", iv)
	if err != nil {
		t.Fatalf("EncryptForm: %v", err)
	}
	if data != loginDataRef {
		t.Fatalf("data mismatch\n got=%s\nwant=%s", data, loginDataRef)
	}
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatalf("data is not valid base64: %v", err)
	}
	if len(decoded)%aes.BlockSize != 0 {
		t.Fatalf("ciphertext length %d is not a multiple of block size", len(decoded))
	}
}

// TestEncryptFormRejectsBadIV 验证加密表单拒绝错误IV 相关行为。
func TestEncryptFormRejectsBadIV(t *testing.T) {
	if _, err := EncryptForm(nil, "", "", "u", "p", "m", "", "short"); !errors.Is(err, ErrInvalidIVLength) {
		t.Fatalf("err=%v, want ErrInvalidIVLength", err)
	}
}
