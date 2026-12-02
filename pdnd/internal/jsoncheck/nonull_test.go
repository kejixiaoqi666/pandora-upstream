package jsoncheck

import "testing"

func TestObjectNoNull(t *testing.T) {
	for _, value := range []string{`{}`, `{"text":"null","number":0,"flag":false,"list":[{},1]}`} {
		if err := ObjectNoNull([]byte(value)); err != nil {
			t.Fatal("拒绝了合法的非空对象：", err)
		}
	}
	for _, value := range []string{`null`, `[]`, `{} {}`, `{"a":null}`, `{"a":[1,null]}`, `{"a":{"b":null}}`, `{"a":1,"a":2}`, `{"x":}`} {
		if err := ObjectNoNull([]byte(value)); err == nil {
			t.Fatal("接受了非法或含空值对象")
		}
	}
	if err := Object([]byte(`{"a":null}`)); err != nil {
		t.Fatal("改变了原Object允许null的契约：", err)
	}
}
