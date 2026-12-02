package profile

import "testing"

func TestAvatarURLHostAndPort(t *testing.T) {
	for _, tc := range []struct {
		authority string
		valid     bool
	}{
		{"example.com:0", false},
		{"example.com:0000", false},
		{"example.com:", true},
		{"example.com:65535", true},
		{"999.999.999.999", false},
		{"1.2.3.256.", false},
		{"1.2.3.4.5", false},
		{"4294967296", false},
		{"192.0.2.1", true},
		{"127.1", true},
		{"123.example.com", true},
		{"[fe80::1%25eth0]", false},
		{"[2001:db8::1]:443", true},
	} {
		t.Run(tc.authority, func(t *testing.T) {
			url := "https://" + tc.authority + "/a.png"
			if got := validHTTPURL(url); got != tc.valid {
				t.Errorf("validHTTPURL(%q) = %v, want %v", url, got, tc.valid)
			}
		})
	}
}
