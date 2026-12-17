package portal

import (
	"crypto/aes"
	"crypto/cipher"
)

// zeroPad 按 Web Portal 约定做 ZeroPadding：长度不是 16 的倍数时在尾部补 0x00
// 到下一个块边界；空输入或整块输入不追加额外块（不同于 PKCS#7）。
func zeroPad(data []byte) []byte {
	rem := len(data) % aes.BlockSize
	if rem == 0 {
		return data
	}
	padded := make([]byte, len(data)+(aes.BlockSize-rem))
	copy(padded, data)
	return padded
}

// EncryptCBC 使用 AES-128-CBC + ZeroPadding 加密 data。
//
// key 与 iv 必须各为 16 字节，否则返回 ErrInvalidKeyLength / ErrInvalidIVLength。
// 空输入返回空切片；长度恰为 16 的倍数的输入不会追加额外填充块。
// 不修改 data/key/iv，返回的密文是新分配的切片。
func EncryptCBC(data, key, iv []byte) ([]byte, error) {
	if len(key) != 16 {
		return nil, ErrInvalidKeyLength
	}
	if len(iv) != 16 {
		return nil, ErrInvalidIVLength
	}
	if len(data) == 0 {
		return []byte{}, nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		// 长度已校验，这里理论上不可达；保留错误返回以防标准库行为变化。
		return nil, err
	}
	padded := zeroPad(data)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out, nil
}

// EncryptWeb 使用固定 WebAESKey 对 data 做 AES-128-CBC + ZeroPadding 加密。
// iv 必须为 16 字节。
func EncryptWeb(data, iv []byte) ([]byte, error) {
	return EncryptCBC(data, WebAESKey, iv)
}
