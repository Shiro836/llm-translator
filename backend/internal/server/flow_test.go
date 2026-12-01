package server

import "testing"

// B-14: the create-translation form must send an explicit, known flow —
// there is no "hybrid" fallback for missing/unknown values.
func TestValidFlow(t *testing.T) {
	cases := []struct {
		flow string
		want bool
	}{
		{"agent", true},
		{"hybrid", true},
		{"", false},
		{"nonsense", false},
		{"Agent", false},
		{" hybrid", false},
	}
	for _, c := range cases {
		if got := validFlow(c.flow); got != c.want {
			t.Errorf("validFlow(%q) = %v, want %v", c.flow, got, c.want)
		}
	}
}
