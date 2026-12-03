package repo

import (
	"reflect"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// 设置行每加一列，settingsUpdates 都要跟着写，否则后台保存会悄悄丢掉这一项。
func TestSettingsUpdatesCoverEveryColumn(t *testing.T) {
	got := settingsUpdates(model.Settings{})
	typ := reflect.TypeOf(model.Settings{})
	for i := 0; i < typ.NumField(); i++ {
		col := ""
		for _, part := range strings.Split(typ.Field(i).Tag.Get("gorm"), ";") {
			if v, ok := strings.CutPrefix(part, "column:"); ok {
				col = v
			}
		}
		if col == "" || col == "id" {
			continue
		}
		if _, ok := got[col]; !ok {
			t.Fatalf("settingsUpdates 漏了列 %s", col)
		}
	}
}
