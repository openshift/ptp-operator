package pkg

import "testing"

func TestGetAliasValue(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		// Mellanox hardware ports with the np suffix.
		{"ens7f1np1", "ens7fx"},
		{"ens2f2np2", "ens2fx"},
		{"ens7f0np0", "ens7fx"},
		{"ens7f1np1.200", "ens7fx.200"},
		// Intel and netdevsim ports.
		{"ens1f0", "ens1fx"},
		{"ens1f1", "ens1fx"},
		{"ens2f0", "ens2fx"},
		{"ens1f0.100", "ens1fx.100"},
		{"enP2s2f0np0", "enP2s2fx"},
		{"eth0", "ethx"},
		// Already aliased and non-interface values pass through.
		{"ens7fx", "ens7fx"},
		{"ens7fx.100", "ens7fx.100"},
		{"CLOCK_REALTIME", "CLOCK_REALTIME"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := GetAliasValue(tt.in); got != tt.want {
			t.Errorf("GetAliasValue(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
