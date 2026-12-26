package contract

import "testing"

func TestContainsHostSecretWithMixedPercentEscapes(t *testing.T) {
	for _, tc := range []struct {
		name, value, secret string
		want                bool
	}{
		{"mixed", "%s fixture%2Fkey %zz %", "fixture/key", true},
		{"invalid prefix", "%%66ixture%2fkey", "fixture/key", true},
		{"ordinary percent retained", "%s fixture%2Fkey", "%s fixture/key", true},
		{"different credential", "%s worker%2Fkey %", "fixture/key", false},
		{"empty secret", "%s worker%2Fkey %", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ContainsHostSecret(tc.value, tc.secret); got != tc.want {
				t.Errorf("ContainsHostSecret=%v, want %v", got, tc.want)
			}
		})
	}
}
