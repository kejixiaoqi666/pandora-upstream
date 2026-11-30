package handler

import "testing"

func TestIsSubPrefix(t *testing.T) {
	for in, want := range map[string]bool{"a1b2c3d4e5f6": true, "A1B2C3D4E5F6": true, "phpmyadmin": false, "a1b2c3d4e5f": false, "a1b2c3d4e5fg": false, "": false} {
		if got := isSubPrefix(in); got != want {
			t.Errorf("%q → %v，要 %v", in, got, want)
		}
	}
}
