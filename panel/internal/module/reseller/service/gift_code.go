package service

// 分销礼品卡的卡密与客户管理编号：都从 30 个不易认错的字符（去掉 0 1 I L O U）里随机取，
// 卡密 16 位（约 78 位熵），管理编号 12 位（约 59 位熵，另要管理密码）。
// 卡密前缀只是显示（后台设置 reseller.gift_card_prefix）：规整时去掉空白、横线、大小写，取最后 16 位，前缀改了旧卡照常能兑。

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"

	"github.com/google/uuid"
)

const (
	giftAlphabet   = "23456789ABCDEFGHJKMNPQRSTVWXYZ"
	giftCodeLen    = 16
	giftHolderLen  = 12
	giftTailLen    = 4
	giftHashCode   = "code:"
	giftHashHolder = "holder:"
)

// randomGiftBody 取 n 位随机字符（crypto/rand，按字母表大小均匀取）。
func randomGiftBody(n int) (string, error) {
	var b strings.Builder
	max := big.NewInt(int64(len(giftAlphabet)))
	for range n {
		i, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("reseller: 生成卡密: %w", err)
		}
		b.WriteByte(giftAlphabet[i.Int64()])
	}
	return b.String(), nil
}

// normalizeGift 把客户输入规整成 n 位正文：转大写、只留字母数字、取最后 n 位（前面的当前缀丢掉），字符都在字母表里才算数。
func normalizeGift(raw string, n int) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(raw) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) < n {
		return "", false
	}
	s = s[len(s)-n:]
	for i := range len(s) {
		if !strings.ContainsRune(giftAlphabet, rune(s[i])) {
			return "", false
		}
	}
	return s, true
}

// groupGift 每 4 位加一个横线。
func groupGift(body string) string {
	parts := make([]string, 0, len(body)/4+1)
	for i := 0; i < len(body); i += 4 {
		parts = append(parts, body[i:min(i+4, len(body))])
	}
	return strings.Join(parts, "-")
}

// formatGiftCode 是给分销商看的完整卡密：前缀-XXXX-XXXX-XXXX-XXXX（没设前缀就不带）。
func formatGiftCode(prefix, body string) string {
	if prefix == "" {
		return groupGift(body)
	}
	return prefix + "-" + groupGift(body)
}

// giftCodeAAD、giftHolderAAD 把封存的卡密、管理编号绑在卡的 id 上。
func giftCodeAAD(id uuid.UUID) []byte   { return []byte("reseller-gift-code:" + id.String()) }
func giftHolderAAD(id uuid.UUID) []byte { return []byte("reseller-gift-holder:" + id.String()) }
