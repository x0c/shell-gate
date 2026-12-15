package main

import "testing"

func TestPTYListenAddressAllowsOnlyLoopback(t *testing.T) {
	for in, want := range map[string]string{
		"localhost:7681": "127.0.0.1:7681",
		"127.0.0.1:0":    "127.0.0.1:0",
		"[::1]:7681":     "[::1]:7681",
	} {
		got, err := ptyListenAddress(in)
		if err != nil || got != want {
			t.Errorf("ptyListenAddress(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, addr := range []string{":7681", "0.0.0.0:7681", "[::]:7681", "192.0.2.10:7681", "terminal.example.com:7681", "localhost"} {
		if _, err := ptyListenAddress(addr); err == nil {
			t.Errorf("ptyListenAddress accepted %q", addr)
		}
	}
}
