package jsoncheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// ObjectNoNull在严格对象检查之外拒绝任意层显式null，避免安全字段静默变成缺省值。
// Object仍保留原有允许null的契约，调用方按自己的配置语义选择。
func ObjectNoNull(data []byte) error {
	if err := Object(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil || token == nil {
			return errors.New("配置不接受空值")
		}
	}
}
