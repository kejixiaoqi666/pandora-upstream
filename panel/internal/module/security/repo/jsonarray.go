package repo

import "encoding/json"

// jsonArray 编成 JSON 数组字符串（nil 切片编成 "[]"），给 jsonb_to_recordset 当一个参数用。
func jsonArray[T any](rows []T) (string, error) {
	if len(rows) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(rows)
	return string(b), err
}
