package main

import "testing"

func TestListenAddress(t *testing.T) {
	for _, tc := range []struct{ addr, port, want string }{
		{"", "", "127.0.0.1:4100"}, {"", "10000", "0.0.0.0:10000"}, {"127.0.0.1:3000", "10000", "127.0.0.1:3000"}, {"", "65536", ""}, {"", "0", ""}, {"", "api", ""},
	} {
		got, err := listenAddress(tc.addr, tc.port)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%+v got %q %v", tc, got, err)
		}
	}
}
