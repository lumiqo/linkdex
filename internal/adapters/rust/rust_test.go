package rust

import "testing"

func TestCompatible(t *testing.T) {
	a := New()
	for _, c := range []struct {
		spec, v string
		ok      bool
	}{
		{"0.3", "0.3.9", true}, {"0.3", "0.4.0", false}, {"1", "1.9.0", true},
		{">=1.2, <2", "1.5.0", true}, {"=1.2.3", "1.2.4", false}, {"*", "7.0.0", true},
	} {
		if got := a.Compatible(c.spec, c.v); got != c.ok {
			t.Errorf("%q vs %q = %v", c.spec, c.v, got)
		}
	}
}
