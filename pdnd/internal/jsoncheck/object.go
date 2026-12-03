// Package jsoncheck 在严格配置解码前拒绝重复对象键，避免后出现的键覆盖安全配置。
package jsoncheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

func Object(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return errors.New("配置必须是 JSON 对象")
	}
	if err := container(d, '{', 0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("配置包含多份 JSON")
	}
	return nil
}

func container(d *json.Decoder, kind json.Delim, depth int) error {
	if depth > 32 {
		return errors.New("配置嵌套过深")
	}
	keys := map[string]bool{}
	for d.More() {
		if kind == '{' {
			key, err := d.Token()
			if err != nil {
				return errors.New("配置 JSON 非法")
			}
			name, ok := key.(string)
			if !ok || keys[name] {
				return errors.New("配置包含重复键")
			}
			keys[name] = true
		}
		token, err := d.Token()
		if err != nil {
			return errors.New("配置 JSON 非法")
		}
		if delim, ok := token.(json.Delim); ok {
			if delim != '{' && delim != '[' {
				return errors.New("配置 JSON 非法")
			}
			if err := container(d, delim, depth+1); err != nil {
				return err
			}
		}
	}
	end, err := d.Token()
	expected := json.Delim('}')
	if kind == '[' {
		expected = ']'
	}
	if err != nil || end != expected {
		return errors.New("配置 JSON 非法")
	}
	return nil
}
