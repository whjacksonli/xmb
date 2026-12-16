package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func setupForwardTestDB(t *testing.T) {
	t.Helper()
	ResetAllForwardProbesForTest()
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() {
		ResetAllForwardProbesForTest()
		_ = database.CloseDB()
	})
}

func TestForwardCRUDPortConflictConfigAndFirewall(t *testing.T) {
	setupForwardTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}
	fwdSvc := &ForwardService{}
	inboundSvc := &InboundService{}

	relayProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "RFC-HK",
		Address:     "203.0.113.10",
		PublicHost:  "rfc-hk.example.com",
		Role:        "relay",
		CountryCode: "HK",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create relay node: %v", err)
	}
	relayNode := relayProv.Node

	landingProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "JP-20",
		Address:     "198.51.100.20",
		PublicHost:  "jp20.example.com",
		Role:        "landing",
		CountryCode: "JP",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create landing node: %v", err)
	}
	landingNode := landingProv.Node

	landingID := landingNode.Id
	landingIb := &model.Inbound{
		UserId:         1,
		NodeID:         &landingID,
		Tag:            "jp20-vless-443",
		Remark:         "JP20-Reality",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		Settings:       `{"clients":[],"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"reality","realitySettings":{"dest":"www.microsoft.com:443","serverNames":["www.microsoft.com"],"privateKey":"priv","shortIds":["abcd"],"settings":{"publicKey":"pubKeyTest123","fingerprint":"chrome"}}}`,
	}
	if err := db.Create(landingIb).Error; err != nil {
		t.Fatalf("create landing inbound: %v", err)
	}

	relayID := relayNode.Id
	relayIb := &model.Inbound{
		UserId:   1,
		NodeID:   &relayID,
		Tag:      "relay-vless-8443",
		Remark:   "Relay-Existing",
		Enable:   true,
		Port:     8443,
		Protocol: model.VLESS,
		Settings: `{"clients":[],"decryption":"none"}`,
	}
	if err := db.Create(relayIb).Error; err != nil {
		t.Fatalf("create relay inbound: %v", err)
	}

	t.Run("auto port allocation and tunnel inbound xray build validation", func(t *testing.T) {
		targetIbID := landingIb.Id
		created, cErr := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID:     relayNode.Id,
			ListenPort:      0,
			Network:         "tcp,udp",
			TargetInboundID: &targetIbID,
			Remark:          "VIP-专线",
		})
		if cErr != nil {
			t.Fatalf("Create forward: %v", cErr)
		}
		if created.ListenPort != 30000 {
			t.Fatalf("expected auto port 30000, got %d", created.ListenPort)
		}
		if created.TargetHost != "jp20.example.com" || created.TargetPort != 443 {
			t.Fatalf("unexpected resolved target %s:%d", created.TargetHost, created.TargetPort)
		}
		if created.RelayNodeName != "RFC-HK" || created.LandingNodeName != "JP-20" {
			t.Fatalf("unexpected enriched node names: relay=%q landing=%q", created.RelayNodeName, created.LandingNodeName)
		}

		rawTunnel, mErr := json.Marshal(created.GenXrayInboundConfig())
		if mErr != nil {
			t.Fatalf("marshal tunnel inbound: %v", mErr)
		}
		if checkErr := xray.CheckAddInbound(rawTunnel); checkErr != nil {
			t.Fatalf("generated tunnel inbound failed xray.CheckAddInbound: %v (%s)", checkErr, string(rawTunnel))
		}
	})

	t.Run("port conflict with inbound and forward while allowing disjoint tcp vs udp", func(t *testing.T) {
		if _, cErr := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID: relayNode.Id,
			ListenPort:  8443,
			Network:     "tcp",
			TargetHost:  "jp20.example.com",
			TargetPort:  443,
		}); cErr == nil || !strings.Contains(cErr.Error(), "8443") {
			t.Fatalf("expected conflict on relay inbound port 8443, got %v", cErr)
		}

		udpFwd, uErr := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID: relayNode.Id,
			ListenPort:  8443,
			Network:     "udp",
			TargetHost:  "jp20.example.com",
			TargetPort:  443,
		})
		if uErr != nil {
			t.Fatalf("expected UDP-only forward on TCP inbound port 8443 to succeed, got %v", uErr)
		}
		defer func() { _ = fwdSvc.Delete(context.Background(), udpFwd.Id) }()

		if _, cErr := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID: relayNode.Id,
			ListenPort:  30000,
			Network:     "tcp",
			TargetHost:  "jp20.example.com",
			TargetPort:  443,
		}); cErr == nil || !strings.Contains(cErr.Error(), "30000") {
			t.Fatalf("expected conflict on existing forward port 30000, got %v", cErr)
		}

		_, _, addIbErr := inboundSvc.AddInbound(&model.Inbound{
			UserId:   1,
			NodeID:   &relayID,
			Port:     30000,
			Protocol: model.VLESS,
			Enable:   true,
			Settings: `{"clients":[],"decryption":"none"}`,
		})
		if addIbErr == nil || !strings.Contains(addIbErr.Error(), "30000") {
			t.Fatalf("expected AddInbound on forward port 30000 to fail with port conflict, got %v", addIbErr)
		}
	})

	t.Run("node xray config and firewall auto rules include active forwards", func(t *testing.T) {
		cfg, cfgErr := nodeSvc.BuildNodeXrayConfig(relayNode.Id)
		if cfgErr != nil {
			t.Fatalf("BuildNodeXrayConfig: %v", cfgErr)
		}
		foundFwdIb := false
		for _, ib := range cfg.InboundConfigs {
			if strings.HasPrefix(ib.Tag, "fwd-") && ib.Protocol == "tunnel" && ib.Port == 30000 {
				foundFwdIb = true
			}
		}
		if !foundFwdIb {
			t.Fatalf("expected fwd-* tunnel inbound on port 30000 in BuildNodeXrayConfig, got %+v", cfg.InboundConfigs)
		}
		if !strings.Contains(string(cfg.RouterConfig), `"fwd-1"`) {
			t.Fatalf("expected fwd-1 -> direct system routing rule in RouterConfig: %s", string(cfg.RouterConfig))
		}

		en := true
		if _, err := nodeSvc.UpdateNodeFirewallSettings(relayNode.Id, NodeFirewallSettingsInput{FwEnabled: &en}); err != nil {
			t.Fatalf("enable firewall draft: %v", err)
		}
		fwView, fwErr := nodeSvc.GetNodeFirewallView(context.Background(), relayNode.Id)
		if fwErr != nil {
			t.Fatalf("GetNodeFirewallView: %v", fwErr)
		}
		if !strings.Contains(fwView.DesiredRuleset, "tcp dport 30000 accept") ||
			!strings.Contains(fwView.DesiredRuleset, "udp dport 30000 accept") {
			t.Fatalf("expected DesiredRuleset to allow forward port 30000 tcp+udp:\n%s", fwView.DesiredRuleset)
		}

		if err := nodeSvc.Delete(relayNode.Id); err == nil {
			t.Fatalf("expected deleting relay node with attached forwards to be rejected")
		}
	})
}

func TestForwardTrafficQuotaProbesSubscriptionAndBulk(t *testing.T) {
	setupForwardTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}
	fwdSvc := &ForwardService{}
	inboundSvc := &InboundService{}
	subSvc := &SubService{}

	relay1Prov, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "RFC",
		Address:    "203.0.113.50",
		PublicHost: "rfc.example.com",
		Role:       "relay",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create relay1: %v", err)
	}
	relay1 := relay1Prov.Node

	relay2Prov, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "DMIT",
		Address:    "203.0.113.51",
		PublicHost: "dmit.example.com",
		Role:       "relay",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create relay2: %v", err)
	}
	relay2 := relay2Prov.Node

	landingProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:       "JP-20",
		Address:    "198.51.100.88",
		PublicHost: "jp20.example.com",
		Role:       "landing",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create landing: %v", err)
	}
	landing := landingProv.Node

	futureMs := time.Now().Add(7 * 24 * time.Hour).UnixMilli()
	clients := []model.Client{
		{
			Email:      "alice@xmb",
			ID:         "11111111-2222-3333-4444-555555555555",
			SubID:      "subalice00000001",
			Flow:       "xtls-rprx-vision",
			ExpiryTime: futureMs,
			Enable:     true,
		},
		{
			Email:      "bob@xmb",
			ID:         "66666666-7777-8888-9999-aaaaaaaaaaaa",
			SubID:      "subbob0000000002",
			Flow:       "xtls-rprx-vision",
			ExpiryTime: futureMs,
			Enable:     true,
		},
	}
	settingsJSON := clientsSettings(t, clients)

	landingID := landing.Id
	landingIb := &model.Inbound{
		UserId:         1,
		NodeID:         &landingID,
		Tag:            "jp20-vless",
		Remark:         "JP-Direct",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		SubSortIndex:   1,
		Settings:       `{"clients":` + extractClientsArrayJSON(t, settingsJSON) + `,"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"reality","realitySettings":{"serverNames":["www.apple.com"],"shortIds":["01ab"],"settings":{"publicKey":"realityPubKeyXYZ","fingerprint":"chrome","spiderX":"/"}}}`,
	}
	if err := db.Create(landingIb).Error; err != nil {
		t.Fatalf("create landing inbound: %v", err)
	}
	if err := inboundSvc.clientService.SyncInbound(nil, landingIb.Id, clients); err != nil {
		t.Fatalf("SyncInbound: %v", err)
	}

	var aliceRec model.ClientRecord
	if err := db.Where("email = ?", "alice@xmb").First(&aliceRec).Error; err != nil {
		t.Fatalf("find alice record: %v", err)
	}

	targetIbID := landingIb.Id
	sharedFwd, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relay1.Id,
		ListenPort:      30100,
		Network:         "tcp,udp",
		TargetInboundID: &targetIbID,
		TotalBytes:      1000,
		Remark:          "共享线路",
	})
	if err != nil {
		t.Fatalf("create sharedFwd: %v", err)
	}

	aliceID := aliceRec.Id
	aliceFwd, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relay1.Id,
		ListenPort:      30101,
		Network:         "tcp,udp",
		TargetInboundID: &targetIbID,
		ClientID:        &aliceID,
		Remark:          "Alice专属",
	})
	if err != nil {
		t.Fatalf("create aliceFwd: %v", err)
	}

	t.Run("subscription expands shared and user-scoped relay links and omits direct landing", func(t *testing.T) {
		aliceSub, err := subSvc.Resolve("subalice00000001", "panel.example.com:2053")
		if err != nil {
			t.Fatalf("Resolve alice: %v", err)
		}
		rawAlice, _ := base64.StdEncoding.DecodeString(aliceSub.Body)
		aliceLines := strings.Split(strings.TrimSpace(string(rawAlice)), "\n")
		if len(aliceLines) != 2 {
			t.Fatalf("expected 2 URIs for alice (2 forwards, direct landing omitted), got %d:\n%s", len(aliceLines), string(rawAlice))
		}
		if strings.Contains(string(rawAlice), "@jp20.example.com:443") {
			t.Fatalf("expected direct landing link omitted when relay forward is configured:\n%s", string(rawAlice))
		}
		if !strings.Contains(aliceLines[0], "@rfc.example.com:30100?") || !strings.Contains(aliceLines[0], "pbk=realityPubKeyXYZ") || !strings.HasSuffix(aliceLines[0], "#RFC%20%E2%86%92%20JP-20") {
			t.Fatalf("unexpected alice shared relay URI: %s", aliceLines[0])
		}
		if !strings.Contains(aliceLines[1], "@rfc.example.com:30101?") {
			t.Fatalf("unexpected alice dedicated relay URI: %s", aliceLines[1])
		}

		bobSub, err := subSvc.Resolve("subbob0000000002", "panel.example.com:2053")
		if err != nil {
			t.Fatalf("Resolve bob: %v", err)
		}
		rawBob, _ := base64.StdEncoding.DecodeString(bobSub.Body)
		bobLines := strings.Split(strings.TrimSpace(string(rawBob)), "\n")
		if len(bobLines) != 1 || !strings.Contains(bobLines[0], "@rfc.example.com:30100?") {
			t.Fatalf("expected 1 URI for bob (shared forward only, direct landing omitted), got %d:\n%s", len(bobLines), string(rawBob))
		}

		shareLinks, lErr := fwdSvc.GetShareLinks(aliceFwd.Id, "panel.example.com:2053")
		if lErr != nil || len(shareLinks) != 1 || shareLinks[0].ClientEmail != "alice@xmb" {
			t.Fatalf("expected 1 share link scoped to alice@xmb, got %+v (%v)", shareLinks, lErr)
		}
	})

	t.Run("traffic accounting credits forward and relay period counters then quota job auto-disables and reset restores", func(t *testing.T) {
		_, _, err := inboundSvc.AddAgentTrafficBatch(relay1.Id, "relay-batch-1", []*xray.Traffic{
			{Tag: sharedFwd.InboundTag(), IsInbound: true, Up: 600, Down: 500},
			{Tag: "direct", IsOutbound: true, Up: 600, Down: 500},
			{Tag: "api", IsInbound: true, Up: 9999, Down: 9999},
		}, nil)
		if err != nil {
			t.Fatalf("AddAgentTrafficBatch: %v", err)
		}

		afterFwd, err := fwdSvc.GetByID(sharedFwd.Id)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if afterFwd.Up != 600 || afterFwd.Down != 500 {
			t.Fatalf("expected forward up=600 down=500, got up=%d down=%d", afterFwd.Up, afterFwd.Down)
		}

		relayNodeAfter, err := nodeSvc.GetById(relay1.Id)
		if err != nil {
			t.Fatalf("GetById relay1: %v", err)
		}
		if relayNodeAfter.PeriodUp != 1200 || relayNodeAfter.PeriodDown != 1000 {
			t.Fatalf("expected relay PeriodUp=1200 PeriodDown=1000 (inbound+outbound excluding api), got %d/%d", relayNodeAfter.PeriodUp, relayNodeAfter.PeriodDown)
		}

		disabled, restored, qErr := fwdSvc.ReconcileQuotas(context.Background())
		if qErr != nil {
			t.Fatalf("ReconcileQuotas: %v", qErr)
		}
		if disabled != 1 || restored != 0 {
			t.Fatalf("expected disabled=1 restored=0, got disabled=%d restored=%d", disabled, restored)
		}

		qFwd, _ := fwdSvc.GetByID(sharedFwd.Id)
		if !qFwd.AutoDisabled || !qFwd.Enable {
			t.Fatalf("expected AutoDisabled=true Enable=true, got %+v", qFwd)
		}

		bobSubAfterDisable, _ := subSvc.Resolve("subbob0000000002", "panel.example.com:2053")
		if bobSubAfterDisable.Body != "" {
			rawBobAfter, _ := base64.StdEncoding.DecodeString(bobSubAfterDisable.Body)
			t.Fatalf("expected auto-disabled forward omitted and direct landing still suppressed for bob, got: %s", string(rawBobAfter))
		}

		resetFwd, rErr := fwdSvc.ResetTraffic(context.Background(), sharedFwd.Id)
		if rErr != nil {
			t.Fatalf("ResetTraffic: %v", rErr)
		}
		if resetFwd.AutoDisabled || resetFwd.Up != 0 || resetFwd.Down != 0 {
			t.Fatalf("expected ResetTraffic to clear counters and AutoDisabled, got %+v", resetFwd)
		}
	})

	t.Run("probe ring buffer caps at 20 and computes loss and consecutive failures", func(t *testing.T) {
		for i := 1; i <= 23; i++ {
			RecordForwardProbes(relay1.Id, []agentproto.ProbeResultItem{
				{ForwardID: sharedFwd.Id, LatencyMs: 20 + i, OK: true},
				{ForwardID: 99999, LatencyMs: 10, OK: true},
			})
		}
		RecordForwardProbes(relay1.Id, []agentproto.ProbeResultItem{
			{ForwardID: sharedFwd.Id, LatencyMs: 0, OK: false},
		})
		RecordForwardProbes(relay1.Id, []agentproto.ProbeResultItem{
			{ForwardID: sharedFwd.Id, LatencyMs: 0, OK: false},
		})

		enriched, err := fwdSvc.GetByID(sharedFwd.Id)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if len(enriched.ProbeSamples) != 20 {
			t.Fatalf("expected ring buffer capped at 20 samples, got %d", len(enriched.ProbeSamples))
		}
		if enriched.ConsecutiveFails != 2 || enriched.LossPct != 10 {
			t.Fatalf("expected ConsecutiveFails=2 LossPct=10, got fails=%d loss=%d", enriched.ConsecutiveFails, enriched.LossPct)
		}
		if _, spoofed := SnapshotForwardProbes()[99999]; spoofed {
			t.Fatalf("expected probe for unowned forward 99999 to be ignored")
		}
	})

	t.Run("bulk renew migrate and topo positions", func(t *testing.T) {
		renewRes, bErr := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:      []int{sharedFwd.Id, aliceFwd.Id},
			Action:   "renew",
			AddDays:  30,
			AddBytes: 1073741824,
		})
		if bErr != nil || renewRes.Updated != 2 {
			t.Fatalf("bulk renew failed: %+v (%v)", renewRes, bErr)
		}

		migRes, mErr := fwdSvc.Bulk(context.Background(), ForwardBulkInput{
			Ids:               []int{aliceFwd.Id},
			Action:            "migrate",
			TargetRelayNodeID: relay2.Id,
		})
		if mErr != nil || migRes.Updated != 1 {
			t.Fatalf("bulk migrate failed: %+v (%v)", migRes, mErr)
		}
		migrated, _ := fwdSvc.GetByID(aliceFwd.Id)
		if migrated.RelayNodeID != relay2.Id || migrated.RelayNodeName != "DMIT" {
			t.Fatalf("expected migrated forward on relay2 DMIT, got %+v", migrated)
		}

		x, y := 120.5, 340.0
		if err := nodeSvc.UpdateTopoPositions([]NodeTopoPositionItem{
			{Id: relay1.Id, TopoX: &x, TopoY: &y},
		}, false); err != nil {
			t.Fatalf("UpdateTopoPositions: %v", err)
		}
		r1Reloaded, _ := nodeSvc.GetById(relay1.Id)
		if r1Reloaded.TopoX == nil || *r1Reloaded.TopoX != 120.5 || r1Reloaded.TopoY == nil || *r1Reloaded.TopoY != 340.0 {
			t.Fatalf("expected saved topo coords 120.5/340.0, got %+v/%+v", r1Reloaded.TopoX, r1Reloaded.TopoY)
		}
		if err := nodeSvc.UpdateTopoPositions(nil, true); err != nil {
			t.Fatalf("reset TopoPositions: %v", err)
		}
		r1Reset, _ := nodeSvc.GetById(relay1.Id)
		if r1Reset.TopoX != nil || r1Reset.TopoY != nil {
			t.Fatalf("expected reset topo coords to be nil, got %+v/%+v", r1Reset.TopoX, r1Reset.TopoY)
		}
	})
}

func TestMultiHopForwardsCyclePreventionForceDirectSubAndAlerts(t *testing.T) {
	setupForwardTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}
	fwdSvc := &ForwardService{}
	inboundSvc := &InboundService{}
	subSvc := &SubService{}
	alertSvc := &AlertService{}

	entryProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "GM HK",
		Address:     "203.0.113.101",
		PublicHost:  "gm-hk.example.com",
		CountryCode: "HK",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create entry node: %v", err)
	}
	entryNode := entryProv.Node

	midProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "Akari HK",
		Address:     "203.0.113.102",
		PublicHost:  "akari-hk.example.com",
		CountryCode: "HK",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create mid node: %v", err)
	}
	midNode := midProv.Node

	endProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "Akari TW",
		Address:     "198.51.100.103",
		PublicHost:  "akari-tw.example.com",
		CountryCode: "TW",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create end node: %v", err)
	}
	endNode := endProv.Node

	for _, nid := range []int{entryNode.Id, midNode.Id, endNode.Id} {
		if err := db.Model(&model.Node{}).Where("id = ?", nid).Updates(map[string]any{
			"status":     "online",
			"xray_state": "running",
		}).Error; err != nil {
			t.Fatalf("mark node online: %v", err)
		}
	}

	futureMs := time.Now().Add(7 * 24 * time.Hour).UnixMilli()
	clients := []model.Client{
		{
			Email:      "multi@xmb",
			ID:         "22222222-3333-4444-5555-666666666666",
			SubID:      "submulti00000001",
			Flow:       "xtls-rprx-vision",
			ExpiryTime: futureMs,
			Enable:     true,
		},
	}
	settingsJSON := clientsSettings(t, clients)

	endNodeID := endNode.Id
	endIb := &model.Inbound{
		UserId:         1,
		NodeID:         &endNodeID,
		Tag:            "tw-vless-443",
		Remark:         "TW-Reality",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		SubSortIndex:   1,
		Settings:       `{"clients":` + extractClientsArrayJSON(t, settingsJSON) + `,"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"reality","realitySettings":{"serverNames":["www.apple.com"],"shortIds":["01ab"],"settings":{"publicKey":"realityPubKeyMulti","fingerprint":"chrome","spiderX":"/"}}}`,
	}
	if err := db.Create(endIb).Error; err != nil {
		t.Fatalf("create end inbound: %v", err)
	}
	if err := inboundSvc.clientService.SyncInbound(nil, endIb.Id, clients); err != nil {
		t.Fatalf("SyncInbound: %v", err)
	}

	entryNodeID := entryNode.Id
	entryIb := &model.Inbound{
		UserId:   1,
		NodeID:   &entryNodeID,
		Tag:      "gm-hk-vless-8443",
		Remark:   "GM-Direct",
		Enable:   true,
		Port:     8443,
		Protocol: model.VLESS,
		Settings: `{"clients":[],"decryption":"none"}`,
	}
	if err := db.Create(entryIb).Error; err != nil {
		t.Fatalf("create entry inbound: %v", err)
	}

	endIbID := endIb.Id
	hop2, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     midNode.Id,
		ListenPort:      30202,
		Network:         "tcp,udp",
		TargetInboundID: &endIbID,
		Remark:          "HK-to-TW",
	})
	if err != nil {
		t.Fatalf("create hop2: %v", err)
	}

	hop2ID := hop2.Id
	hop1, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     entryNode.Id,
		ListenPort:      30101,
		Network:         "tcp,udp",
		TargetForwardID: &hop2ID,
		Remark:          "GM-to-Akari",
	})
	if err != nil {
		t.Fatalf("create hop1: %v", err)
	}

	t.Run("resolves multi-hop endpoint enrichment and cascades downstream port and host updates", func(t *testing.T) {
		if hop1.TargetHost != "akari-hk.example.com" || hop1.TargetPort != 30202 {
			t.Fatalf("expected hop1 target akari-hk.example.com:30202, got %s:%d", hop1.TargetHost, hop1.TargetPort)
		}
		if hop1.LandingNodeID != midNode.Id || hop1.TerminalNodeID != endNode.Id || hop1.TerminalInboundID != endIb.Id {
			t.Fatalf("unexpected hop1 enrichment: landing=%d termNode=%d termIb=%d", hop1.LandingNodeID, hop1.TerminalNodeID, hop1.TerminalInboundID)
		}
		if hop1.ChainDisplay != "GM HK → Akari HK → Akari TW" {
			t.Fatalf("unexpected hop1 ChainDisplay: %q", hop1.ChainDisplay)
		}

		en := true
		if _, uErr := fwdSvc.Update(context.Background(), hop2.Id, ForwardFormInput{
			RelayNodeID:     midNode.Id,
			ListenPort:      30299,
			Network:         "tcp,udp",
			TargetInboundID: &endIbID,
			Remark:          "HK-to-TW",
			Enable:          &en,
		}); uErr != nil {
			t.Fatalf("update hop2 port: %v", uErr)
		}
		reloadedHop1, gErr := fwdSvc.GetByID(hop1.Id)
		if gErr != nil {
			t.Fatalf("GetByID hop1: %v", gErr)
		}
		if reloadedHop1.TargetPort != 30299 {
			t.Fatalf("expected hop1 TargetPort cascaded to 30299, got %d", reloadedHop1.TargetPort)
		}

		SyncLandingNodeForwardsTargetHost(context.Background(), midNode.Id, "akari-hk-v2.example.com")
		reloadedHop1AfterHost, _ := fwdSvc.GetByID(hop1.Id)
		if reloadedHop1AfterHost.TargetHost != "akari-hk-v2.example.com" {
			t.Fatalf("expected hop1 TargetHost cascaded to akari-hk-v2.example.com, got %q", reloadedHop1AfterHost.TargetHost)
		}
	})

	t.Run("rejects mutual target conflict self-loop same-node chain and multi-hop cycle", func(t *testing.T) {
		if _, cErr := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID:     entryNode.Id,
			TargetInboundID: &endIbID,
			TargetForwardID: &hop2ID,
		}); cErr == nil || !strings.Contains(cErr.Error(), "不能同时") {
			t.Fatalf("expected mutual exclusion error, got %v", cErr)
		}

		hop1ID := hop1.Id
		if _, uErr := fwdSvc.Update(context.Background(), hop1.Id, ForwardFormInput{
			RelayNodeID:     entryNode.Id,
			ListenPort:      30101,
			TargetForwardID: &hop1ID,
		}); uErr == nil || !strings.Contains(uErr.Error(), "环") {
			t.Fatalf("expected self-loop error, got %v", uErr)
		}

		if _, cErr := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID:     midNode.Id,
			ListenPort:      30300,
			TargetForwardID: &hop2ID,
		}); cErr == nil || !strings.Contains(cErr.Error(), "环") {
			t.Fatalf("expected same-node forward chain rejection, got %v", cErr)
		}

		if _, uErr := fwdSvc.Update(context.Background(), hop2.Id, ForwardFormInput{
			RelayNodeID:     midNode.Id,
			ListenPort:      30299,
			TargetForwardID: &hop1ID,
		}); uErr == nil || !strings.Contains(uErr.Error(), "环") {
			t.Fatalf("expected A -> B -> A forward cycle rejection, got %v", uErr)
		}

		entryIbID := entryIb.Id
		if _, uErr := fwdSvc.Update(context.Background(), hop2.Id, ForwardFormInput{
			RelayNodeID:     midNode.Id,
			ListenPort:      30299,
			TargetInboundID: &entryIbID,
		}); uErr == nil || !strings.Contains(uErr.Error(), "环") {
			t.Fatalf("expected A -> B -> A inbound cycle rejection, got %v", uErr)
		}
	})

	t.Run("subscription exports only chain head by default and respects forceDirectSub on hop and inbound", func(t *testing.T) {
		sub1, err := subSvc.Resolve("submulti00000001", "panel.example.com:2053")
		if err != nil {
			t.Fatalf("Resolve default: %v", err)
		}
		raw1, _ := base64.StdEncoding.DecodeString(sub1.Body)
		lines1 := strings.Split(strings.TrimSpace(string(raw1)), "\n")
		if len(lines1) != 1 {
			t.Fatalf("expected 1 URI (chain head only), got %d:\n%s", len(lines1), string(raw1))
		}
		if !strings.Contains(lines1[0], "@gm-hk.example.com:30101?") ||
			!strings.Contains(lines1[0], "#GM%20HK%20%E2%86%92%20Akari%20HK%20%E2%86%92%20Akari%20TW") {
			t.Fatalf("unexpected chain head URI: %s", lines1[0])
		}

		hop1Links, lErr := fwdSvc.GetShareLinks(hop1.Id, "panel.example.com:2053")
		if lErr != nil || len(hop1Links) != 1 || hop1Links[0].Remark != "GM HK → Akari HK → Akari TW" {
			t.Fatalf("unexpected multi-hop GetShareLinks: %+v (%v)", hop1Links, lErr)
		}

		forceTrue := true
		en := true
		if _, err := fwdSvc.Update(context.Background(), hop2.Id, ForwardFormInput{
			RelayNodeID:     midNode.Id,
			ListenPort:      30299,
			Network:         "tcp,udp",
			TargetInboundID: &endIbID,
			Remark:          "HK-to-TW",
			Enable:          &en,
			ForceDirectSub:  &forceTrue,
		}); err != nil {
			t.Fatalf("enable hop2 forceDirectSub: %v", err)
		}
		if err := db.Model(&model.Inbound{}).Where("id = ?", endIb.Id).Update("force_direct_sub", true).Error; err != nil {
			t.Fatalf("enable inbound forceDirectSub: %v", err)
		}

		sub2, err := subSvc.Resolve("submulti00000001", "panel.example.com:2053")
		if err != nil {
			t.Fatalf("Resolve with forceDirectSub: %v", err)
		}
		raw2, _ := base64.StdEncoding.DecodeString(sub2.Body)
		lines2 := strings.Split(strings.TrimSpace(string(raw2)), "\n")
		if len(lines2) != 3 {
			t.Fatalf("expected 3 URIs (direct + middle hop + chain head), got %d:\n%s", len(lines2), string(raw2))
		}
		joined2 := string(raw2)
		if !strings.Contains(joined2, "@akari-tw.example.com:443?") ||
			!strings.Contains(joined2, "@akari-hk.example.com:30299?") ||
			!strings.Contains(joined2, "@gm-hk.example.com:30101?") {
			t.Fatalf("expected all 3 endpoints present in:\n%s", joined2)
		}

		forceFalse := false
		_, _ = fwdSvc.Update(context.Background(), hop2.Id, ForwardFormInput{
			RelayNodeID:     midNode.Id,
			ListenPort:      30299,
			Network:         "tcp,udp",
			TargetInboundID: &endIbID,
			Enable:          &en,
			ForceDirectSub:  &forceFalse,
		})
		_ = db.Model(&model.Inbound{}).Where("id = ?", endIb.Id).Update("force_direct_sub", false).Error
	})

	t.Run("disabling or deleting downstream hop suppresses dead sub link and raises broken-chain alert", func(t *testing.T) {
		if _, err := fwdSvc.SetEnable(context.Background(), hop2.Id, false); err != nil {
			t.Fatalf("disable hop2: %v", err)
		}
		subDisabled, _ := subSvc.Resolve("submulti00000001", "panel.example.com:2053")
		if subDisabled.Body != "" {
			raw, _ := base64.StdEncoding.DecodeString(subDisabled.Body)
			t.Fatalf("expected broken chain omitted from subscription when hop2 disabled, got:\n%s", string(raw))
		}

		alerts1, aErr := alertSvc.List(time.Now().UTC())
		if aErr != nil {
			t.Fatalf("AlertService.List: %v", aErr)
		}
		wantAlertID := "fwd-chain-" + itoaTest(hop1.Id)
		foundWarn := false
		for _, a := range alerts1 {
			if a.ID == wantAlertID && a.Level == "warn" && strings.Contains(a.Text, "已停用") {
				foundWarn = true
			}
		}
		if !foundWarn {
			t.Fatalf("expected warn broken-chain alert %s in %+v", wantAlertID, alerts1)
		}

		if err := fwdSvc.Delete(context.Background(), hop2.Id); err != nil {
			t.Fatalf("delete hop2: %v", err)
		}
		alerts2, aErr := alertSvc.List(time.Now().UTC())
		if aErr != nil {
			t.Fatalf("AlertService.List after delete: %v", aErr)
		}
		foundDanger := false
		for _, a := range alerts2 {
			if a.ID == wantAlertID && a.Level == "danger" && strings.Contains(a.Text, "删除") {
				foundDanger = true
			}
		}
		if !foundDanger {
			t.Fatalf("expected danger broken-chain alert %s after hop2 deletion in %+v", wantAlertID, alerts2)
		}
	})
}
