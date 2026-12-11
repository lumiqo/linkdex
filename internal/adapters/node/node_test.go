package node

import "testing"

func TestCompatible(t *testing.T) {
	a := New()
	for _, c := range []struct {
		spec, v string
		ok      bool
	}{
		{"^1.0.0", "1.2.0", true}, {"^1.0.0", "2.0.0", false}, {"~1.2.0", "1.3.0", false},
		{"workspace:*", "9.0.0", true}, {"latest", "1.0.0", true}, {">=1 <3 || ^5", "5.1.0", true},
		{"^1.0.0", "1.1.0-beta.1", true},
	} {
		if got := a.Compatible(c.spec, c.v); got != c.ok {
			t.Errorf("%q vs %q = %v", c.spec, c.v, got)
		}
	}
}
