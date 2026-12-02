package jsoncheck

import "testing"

func TestObject(t *testing.T) {
	for _, s := range []string{`{}`, `{"a":[1,{},true,null,"x"]}`, `{"a":{"b":1},"b":1}`} {
		if err := Object([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{`null`, `[]`, `{"a":1,"a":2}`, `{"x":{"a":1,"a":2}}`, `{} {}`, `{"x":}`} {
		if err := Object([]byte(s)); err == nil {
			t.Fatal("接受了非法输入")
		}
	}
}
