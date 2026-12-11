package python

import "testing"

func TestCompatible(t *testing.T) {
	a := New()
	for _, c := range []struct {
		spec, v string
		ok      bool
	}{
		{">=1.0,<2", "1.5.0", true}, {">=1.0,<2", "2.0", false}, {"~=1.4", "1.9", true},
		{"~=1.4", "2.0", false}, {"==1.*", "1.3", true}, {"==1.*", "2.0", false},
		{"!=1.0", "1.0", false}, {"", "9", true}, {">=1.0rc1", "1.0", true},
	} {
		if got := a.Compatible(c.spec, c.v); got != c.ok {
			t.Errorf("%q vs %q = %v", c.spec, c.v, got)
		}
	}
	if Normalize("My_Lib.X") != "my-lib-x" {
		t.Error("normalize")
	}
}
