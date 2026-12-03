package repo

import "testing"

func TestListOrderBy(t *testing.T) {
	cases := []struct {
		p    ListParams
		want string
	}{
		{ListParams{}, "created_at DESC, id DESC"},
		{ListParams{Asc: true}, "created_at ASC, id ASC"},
		{ListParams{ByAmount: true}, "total_amount DESC, created_at DESC, id DESC"},
		{ListParams{ByAmount: true, Asc: true}, "total_amount ASC, created_at DESC, id DESC"},
	}
	for _, c := range cases {
		if got := listOrderBy(c.p); got != c.want {
			t.Fatalf("%+v：应为 %q，得到 %q", c.p, c.want, got)
		}
	}
}
