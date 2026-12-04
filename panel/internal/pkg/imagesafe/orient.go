package imagesafe

// JPEG 的 EXIF 方向：手机拍的照片常把「怎么摆」写在 EXIF 里而不是转像素。剥掉 EXIF 后图会躺倒，
// 所以带方向（2–8）的拒收，由浏览器摆正后再传。只读 APP1 里 IFD0 的 0x0112 一个标签，读不懂一律当 1（不转），从不报错；
// 不引第三方 EXIF 库：那些库都不再维护，而这里只要一个整数，解析面越小越好。

import "encoding/binary"

// jpegOrientation 返回 EXIF 方向（1–8）；没有或读不懂回 1。
func jpegOrientation(b []byte) int {
	i := 2 // 跳过 SOI
	for i+4 <= len(b) {
		if b[i] != 0xFF {
			return 1
		}
		marker := b[i+1]
		if marker == 0xD8 || (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01 {
			i += 2
			continue
		}
		if marker == 0xDA || marker == 0xD9 { // 扫描数据开始或文件结束：后面不会再有 APP1
			return 1
		}
		n := int(binary.BigEndian.Uint16(b[i+2:]))
		if n < 2 || i+2+n > len(b) {
			return 1
		}
		seg := b[i+4 : i+2+n]
		if marker == 0xE1 && len(seg) >= 6 && string(seg[:6]) == "Exif\x00\x00" {
			return tiffOrientation(seg[6:])
		}
		i += 2 + n
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	off := int(bo.Uint32(t[4:]))
	if off < 8 || off+2 > len(t) {
		return 1
	}
	count := int(bo.Uint16(t[off:]))
	for k := range count {
		e := off + 2 + 12*k
		if e+12 > len(t) {
			return 1
		}
		if bo.Uint16(t[e:]) == 0x0112 && bo.Uint16(t[e+2:]) == 3 { // SHORT
			v := int(bo.Uint16(t[e+8:]))
			if v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}
