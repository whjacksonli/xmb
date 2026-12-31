package realityscan

import (
	"crypto/tls"
	"testing"
	"time"
)

func TestDefaultCandidatesExcludeMicrosoftWWW(t *testing.T) {
	for _, target := range DefaultCandidates() {
		host, _, err := SplitTarget(target, 443)
		if err != nil {
			t.Fatalf("invalid default target %q: %v", target, err)
		}
		if host == "www.microsoft.com" {
			t.Errorf("unexpected default REALITY target %q", target)
		}
	}
}

func TestTLSVersionAndCurveNames(t *testing.T) {
	t.Run("tls_versions", func(t *testing.T) {
		cases := map[uint16]string{
			tls.VersionTLS13: "1.3",
			tls.VersionTLS12: "1.2",
			tls.VersionTLS11: "1.1",
			tls.VersionTLS10: "1.0",
			0:                "unknown",
		}
		for in, want := range cases {
			if got := TLSVersionName(in); got != want {
				t.Errorf("TLSVersionName(%d) = %q, want %q", in, got, want)
			}
		}
	})

	t.Run("curves", func(t *testing.T) {
		cases := map[tls.CurveID]string{
			tls.X25519:         "X25519",
			tls.X25519MLKEM768: "X25519MLKEM768",
			tls.CurveP256:      "P-256",
			0:                  "",
		}
		for in, want := range cases {
			if got := CurveName(in); got != want {
				t.Errorf("CurveName(%d) = %q, want %q", in, got, want)
			}
		}
	})
}

func TestFilterUsableSANsAndSplitTarget(t *testing.T) {
	got := FilterUsableSANs([]string{"example.com", "*.example.com", "", " a.com "})
	if len(got) != 2 || got[0] != "example.com" || got[1] != "a.com" {
		t.Fatalf("FilterUsableSANs = %v, want [example.com a.com]", got)
	}

	host, port, err := SplitTarget("example.com", 8443)
	if err != nil || host != "example.com" || port != 8443 {
		t.Fatalf("SplitTarget default port got (%q, %d, %v)", host, port, err)
	}

	if _, _, err := SplitTarget("bad host!", 443); err == nil {
		t.Fatalf("expected error for invalid host")
	}
}

func TestEnsureTargetHostInSANs(t *testing.T) {
	filtered := FilterUsableSANs([]string{"*.amazon.com", "amazon.com", "amzn.com", "buybox.amazon.com"})
	merged := EnsureTargetHostInSANs("www.amazon.com", filtered)
	if len(merged) != 4 || merged[0] != "www.amazon.com" {
		t.Fatalf("EnsureTargetHostInSANs = %v, want www.amazon.com first", merged)
	}

	dedup := EnsureTargetHostInSANs("www.cloudflare.com", []string{"cloudflare.com", "WWW.CLOUDFLARE.COM", "one.one.one.one"})
	if len(dedup) != 3 || dedup[0] != "www.cloudflare.com" || dedup[1] != "cloudflare.com" || dedup[2] != "one.one.one.one" {
		t.Fatalf("EnsureTargetHostInSANs dedup = %v", dedup)
	}

	ipSkipped := EnsureTargetHostInSANs("1.1.1.1", []string{"one.one.one.one"})
	if len(ipSkipped) != 1 || ipSkipped[0] != "one.one.one.one" {
		t.Fatalf("EnsureTargetHostInSANs IP = %v, want unchanged", ipSkipped)
	}
}

func TestScanTargetListBlocksPrivateAddresses(t *testing.T) {
	results, err := ScanTargetList([]string{"127.0.0.1:443", "10.0.0.1", "bad host!"}, 443, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("ScanTargetList unexpected error: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("ScanTargetList returned %d results, want 3", len(results))
	}
	for _, r := range results {
		if r.Feasible {
			t.Errorf("result %q unexpectedly feasible", r.Target)
		}
		if r.Reason == "" {
			t.Errorf("result %q missing reason", r.Target)
		}
	}
}
