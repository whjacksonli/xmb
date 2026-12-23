package outbound

import "testing"

func TestSocksEndpoints(t *testing.T) {
	server := map[string]any{"address": "proxy.example", "port": float64(1080)}
	for _, tc := range []struct {
		name     string
		settings map[string]any
	}{
		{"flat", server},
		{"legacy", map[string]any{"servers": []any{server}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := extractOutboundEndpoints(map[string]any{"protocol": "socks", "settings": tc.settings})
			if len(got) != 1 || got[0] != "proxy.example:1080" {
				t.Fatalf("endpoints = %v", got)
			}
		})
	}
}
