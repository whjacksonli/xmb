package service

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func TestExternalProxyURIParseAndLosslessRewrite(t *testing.T) {
	cases := []struct {
		name         string
		raw          string
		newHost      string
		newPort      int
		newRemark    string
		wantProtocol string
		wantPrefix   string
		wantContains []string
	}{
		{
			name:         "vless-reality-preserves-uuid-and-query",
			raw:          "vless://11111111-2222-3333-4444-555555555555@orig.example.com:8443?type=xhttp&security=reality&pbk=PubKeyXYZ&sid=abcd&sni=www.apple.com&fp=chrome&extra=%7B%22xPaddingBytes%22%3A%22100-1000%22%7D#OrigName",
			newHost:      "cn-front.example.com",
			newPort:      21001,
			newRemark:    "深圳前置 → 新加坡外部",
			wantProtocol: "vless",
			wantPrefix:   "vless://11111111-2222-3333-4444-555555555555@cn-front.example.com:21001?",
			wantContains: []string{
				"pbk=PubKeyXYZ",
				"extra=%7B%22xPaddingBytes%22%3A%22100-1000%22%7D",
				"#%E6%B7%B1%E5%9C%B3%E5%89%8D%E7%BD%AE%20%E2%86%92%20%E6%96%B0%E5%8A%A0%E5%9D%A1%E5%A4%96%E9%83%A8",
			},
		},
		{
			name:         "ss-sip002-preserves-credentials",
			raw:          "ss://MjAyMi1ibGFrZTMtYWVzLTEyOC1nY206c2VjcmV0S2V5MTIz@9.9.9.9:8388#SG-SS",
			newHost:      "1.2.3.4",
			newPort:      30088,
			newRemark:    "前置A → SG-SS",
			wantProtocol: "shadowsocks",
			wantPrefix:   "ss://MjAyMi1ibGFrZTMtYWVzLTEyOC1nY206c2VjcmV0S2V5MTIz@1.2.3.4:30088#",
			wantContains: []string{"MjAyMi1ibGFrZTMtYWVzLTEyOC1nY206c2VjcmV0S2V5MTIz@1.2.3.4:30088"},
		},
		{
			name:         "ss-legacy-base64",
			raw:          "ss://" + base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:myPass999@8.8.4.4:9000")) + "#LegacySS",
			newHost:      "2001:db8::1",
			newPort:      40001,
			newRemark:    "IPv6入口",
			wantProtocol: "shadowsocks",
			wantPrefix:   "ss://",
			wantContains: []string{"@[2001:db8::1]:40001#IPv6%E5%85%A5%E5%8F%A3"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := ParseExternalProxyURI(tc.raw)
			if err != nil {
				t.Fatalf("ParseExternalProxyURI failed: %v", err)
			}
			if parsed.Protocol != tc.wantProtocol {
				t.Fatalf("protocol = %q, want %q", parsed.Protocol, tc.wantProtocol)
			}
			rewritten, err := RewriteExternalProxyURI(tc.raw, tc.newHost, tc.newPort, tc.newRemark)
			if err != nil {
				t.Fatalf("RewriteExternalProxyURI failed: %v", err)
			}
			if !strings.HasPrefix(rewritten, tc.wantPrefix) {
				t.Fatalf("rewritten = %q, want prefix %q", rewritten, tc.wantPrefix)
			}
			for _, sub := range tc.wantContains {
				if !strings.Contains(rewritten, sub) {
					t.Fatalf("rewritten %q missing %q", rewritten, sub)
				}
			}
		})
	}
}

func TestExternalFrontNestedForwardsCustomSubRemarkAndOrdering(t *testing.T) {
	db := initTrafficTestDB(t)
	nodeSvc := &NodeService{}
	fwdSvc := &ForwardService{}
	inboundSvc := &InboundService{}
	subSvc := &SubService{}
	alertSvc := &AlertService{}

	if _, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name: "缺地址前置",
		Mode: "external",
	}, "panel.example.com:2053", true); err == nil {
		t.Fatal("expected external node without publicHost to fail")
	}

	frontAProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "深圳前置A",
		Mode:        "external",
		PublicHost:  "sz-a.example.com",
		CountryCode: "CN",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create frontA: %v", err)
	}
	frontA := frontAProv.Node
	if !frontA.IsExternal() || frontA.IsAgent() || frontAProv.NodeToken != "" {
		t.Fatalf("unexpected frontA state: %+v token=%q", frontA, frontAProv.NodeToken)
	}

	frontBProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "广州前置B",
		Mode:        "external",
		PublicHost:  "gz-b.example.com",
		CountryCode: "CN",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create frontB: %v", err)
	}
	frontB := frontBProv.Node

	frontAID := frontA.Id
	if _, _, ibErr := inboundSvc.AddInbound(&model.Inbound{
		UserId:         1,
		NodeID:         &frontAID,
		Tag:            "bad-ext-ib",
		Enable:         true,
		Port:           12345,
		Protocol:       model.VLESS,
		Settings:       `{"clients":[],"decryption":"none"}`,
		StreamSettings: `{"network":"tcp"}`,
	}); ibErr == nil {
		t.Fatal("expected AddInbound on external node to be rejected")
	}

	alerts, aErr := alertSvc.List(time.Now().UTC())
	if aErr != nil {
		t.Fatalf("AlertService.List: %v", aErr)
	}
	for _, a := range alerts {
		if strings.Contains(a.Text, frontA.Name) || strings.Contains(a.Text, frontB.Name) {
			t.Fatalf("external front node should never trigger alerts, got %+v", a)
		}
	}

	relayHK := &model.Node{
		Name:           "香港跳板",
		Address:        "hk-relay.example.com",
		PublicHost:     "hk-relay.example.com",
		Port:           443,
		Scheme:         "https",
		Enable:         true,
		Status:         "online",
		Mode:           "agent",
		AgentTokenHash: "hash-hk-relay",
	}
	landingJP := &model.Node{
		Name:           "东京落地",
		Address:        "jp-land.example.com",
		PublicHost:     "jp-land.example.com",
		Port:           443,
		Scheme:         "https",
		Enable:         true,
		Status:         "online",
		Mode:           "agent",
		AgentTokenHash: "hash-jp-land",
	}
	if err := db.Create(relayHK).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(landingJP).Error; err != nil {
		t.Fatal(err)
	}

	clients := []model.Client{
		{
			Email:  "owner@xmb",
			ID:     "aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb",
			SubID:  "ownersubtoken888",
			Flow:   "xtls-rprx-vision",
			Enable: true,
		},
	}
	settingsJSON := clientsSettings(t, clients)
	jpID := landingJP.Id
	jpIb := &model.Inbound{
		UserId:         1,
		NodeID:         &jpID,
		Tag:            "jp-vless",
		Remark:         "东京直连",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		ForceDirectSub: true,
		Settings:       `{"clients":` + extractClientsArrayJSON(t, settingsJSON) + `,"decryption":"none","encryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(jpIb).Error; err != nil {
		t.Fatal(err)
	}
	if err := inboundSvc.clientService.SyncInbound(nil, jpIb.Id, clients); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	jpIbID := jpIb.Id
	hkFwd, err := fwdSvc.Create(ctx, ForwardFormInput{
		RelayNodeID:     relayHK.Id,
		ListenPort:      31001,
		TargetInboundID: &jpIbID,
	})
	if err != nil {
		t.Fatalf("create hkFwd: %v", err)
	}
	if err := db.Model(&model.Forward{}).Where("id = ?", hkFwd.Id).Updates(map[string]any{
		"up":   int64(1048576),
		"down": int64(2097152),
	}).Error; err != nil {
		t.Fatal(err)
	}

	hkFwdID := hkFwd.Id
	frontBFwd, err := fwdSvc.Create(ctx, ForwardFormInput{
		RelayNodeID:     frontB.Id,
		ListenPort:      21002,
		TargetForwardID: &hkFwdID,
		TargetHost:      "10.88.0.2",
	})
	if err != nil {
		t.Fatalf("create frontBFwd: %v", err)
	}
	if !frontBFwd.TargetHostCustom || frontBFwd.TargetHost != "10.88.0.2" {
		t.Fatalf("expected custom internal target host preserved, got custom=%v host=%q", frontBFwd.TargetHostCustom, frontBFwd.TargetHost)
	}

	SyncLandingNodeForwardsTargetHost(ctx, relayHK.Id, "hk-new-public.example.com")
	reloadedBFwd, err := fwdSvc.GetByID(frontBFwd.Id)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedBFwd.TargetHost != "10.88.0.2" {
		t.Fatalf("custom target host was overwritten: %q", reloadedBFwd.TargetHost)
	}

	frontBFwdID := frontBFwd.Id
	frontAFwd, err := fwdSvc.Create(ctx, ForwardFormInput{
		RelayNodeID:     frontA.Id,
		ListenPort:      21001,
		TargetForwardID: &frontBFwdID,
	})
	if err != nil {
		t.Fatalf("create frontAFwd: %v", err)
	}
	if frontAFwd.DownstreamUp != 1048576 || frontAFwd.DownstreamDown != 2097152 {
		t.Fatalf("expected downstream reference traffic from hkFwd, got up=%d down=%d src=%q", frontAFwd.DownstreamUp, frontAFwd.DownstreamDown, frontAFwd.DownstreamSource)
	}

	extSS := "ss://MjAyMi1ibGFrZTMtYWVzLTEyOC1nY206ZXh0ZXJuYWxTZWNyZXQ=@198.51.100.88:9388#UnmanagedSG"
	extFwdOnHK, err := fwdSvc.Create(ctx, ForwardFormInput{
		RelayNodeID:  relayHK.Id,
		ListenPort:   31002,
		TargetHost:   "198.51.100.88",
		TargetPort:   9388,
		ExternalLink: extSS,
		Remark:       "新加坡独服SS",
	})
	if err != nil {
		t.Fatalf("create extFwdOnHK: %v", err)
	}
	extFwdOnHKID := extFwdOnHK.Id
	extEntryOnFrontA, err := fwdSvc.Create(ctx, ForwardFormInput{
		RelayNodeID:     frontA.Id,
		ListenPort:      21003,
		TargetForwardID: &extFwdOnHKID,
		SubRemark:       "专线入口 · 新加坡SS",
	})
	if err != nil {
		t.Fatalf("create extEntryOnFrontA: %v", err)
	}

	preview, err := subSvc.PreviewByEmail("owner@xmb", "panel.example.com:2053")
	if err != nil {
		t.Fatalf("PreviewByEmail: %v", err)
	}
	if len(preview) != 3 {
		t.Fatalf("expected 3 preview items (direct + nested inbound chain + nested external SS chain), got %d: %+v", len(preview), preview)
	}

	reversedKeys := []string{
		preview[2].Key,
		preview[1].Key,
		preview[0].Key,
	}
	if err := subSvc.SaveOrderByEmail("owner@xmb", SubOrderSaveInput{
		Keys:        reversedKeys,
		ApplyGlobal: true,
	}); err != nil {
		t.Fatalf("SaveOrderByEmail: %v", err)
	}

	subRes, err := subSvc.Resolve("ownersubtoken888", "panel.example.com:2053")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(subRes.Body)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(decoded)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 subscription lines, got %d:\n%s", len(lines), string(decoded))
	}
	if !strings.HasPrefix(lines[0], "ss://MjAyMi1ibGFrZTMtYWVzLTEyOC1nY206ZXh0ZXJuYWxTZWNyZXQ=@sz-a.example.com:21003#") {
		t.Fatalf("expected line[0] to be reordered external SS chain keeping original credentials, got: %s", lines[0])
	}
	if !strings.HasPrefix(lines[1], "vless://aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb@sz-a.example.com:21001?") {
		t.Fatalf("expected line[1] to be nested frontA -> frontB -> HK -> JP chain, got: %s", lines[1])
	}
	if !strings.Contains(lines[1], "%E6%B7%B1%E5%9C%B3%E5%89%8D%E7%BD%AEA%20%E2%86%92%20%E5%B9%BF%E5%B7%9E%E5%89%8D%E7%BD%AEB%20%E2%86%92%20%E9%A6%99%E6%B8%AF%E8%B7%B3%E6%9D%BF%20%E2%86%92%20%E4%B8%9C%E4%BA%AC%E8%90%BD%E5%9C%B0") {
		t.Fatalf("expected full 4-node chain name on line[1], got: %s", lines[1])
	}
	_ = extEntryOnFrontA
}
