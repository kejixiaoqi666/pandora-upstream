package crypto

import "unicode/utf8"

// SecretTail 返回给后台核对用的密钥末 4 位。不足 8 个字符的密钥不回末位（回了等于交出一半），返回空串。
func SecretTail(plain string) string {
	if utf8.RuneCountInString(plain) < 8 {
		return ""
	}
	r := []rune(plain)
	return string(r[len(r)-4:])
}
