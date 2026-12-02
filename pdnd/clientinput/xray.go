package clientinput

import "errors"

// Xray 尚无已约定的 HY3 节点表达；不能自造 servers 结构冒充兼容。
func decodeXray([]byte) (Node, error) {
	return Node{}, errors.New("尚无已定义的 Xray HY3 节点映射，暂不支持导入")
}
