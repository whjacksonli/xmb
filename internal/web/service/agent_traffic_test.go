package service

import (
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func TestAgentTrafficBatchIdempotencyAndCrossNodeDisable(t *testing.T) {
	db := initTrafficTestDB(t)
	svc := &InboundService{}

	node1 := &model.Node{Name: "hk-1", Address: "hk1.example.com", Port: 443, Scheme: "https", Enable: true, Mode: "agent", AgentTokenHash: "hash1", ConfigRev: 1}
	node2 := &model.Node{Name: "jp-1", Address: "jp1.example.com", Port: 443, Scheme: "https", Enable: true, Mode: "agent", AgentTokenHash: "hash2", ConfigRev: 1}
	if err := db.Create(node1).Error; err != nil {
		t.Fatalf("create node1: %v", err)
	}
	if err := db.Create(node2).Error; err != nil {
		t.Fatalf("create node2: %v", err)
	}

	clientList := []model.Client{
		{Email: "shared@x", ID: "11111111-1111-1111-1111-111111111111", SubID: "subshared12345678", Enable: true, TotalGB: 1000},
	}
	settingsJSON := clientsSettings(t, clientList)

	n1ID := node1.Id
	n2ID := node2.Id
	ib1 := &model.Inbound{UserId: 1, NodeID: &n1ID, Tag: "n1-vless", Enable: true, Port: 443, Protocol: model.VLESS, Settings: settingsJSON}
	ib2 := &model.Inbound{UserId: 1, NodeID: &n2ID, Tag: "n2-vless", Enable: true, Port: 443, Protocol: model.VLESS, Settings: settingsJSON}
	if err := db.Create(ib1).Error; err != nil {
		t.Fatalf("create ib1: %v", err)
	}
	if err := db.Create(ib2).Error; err != nil {
		t.Fatalf("create ib2: %v", err)
	}
	if err := svc.clientService.SyncInbound(nil, ib1.Id, clientList); err != nil {
		t.Fatalf("sync ib1: %v", err)
	}
	if err := svc.clientService.SyncInbound(nil, ib2.Id, clientList); err != nil {
		t.Fatalf("sync ib2: %v", err)
	}
	seedClientRow(t, "shared@x", ib1.Id, 0, 0, 1000)

	traffics1 := []*xray.Traffic{{IsInbound: true, Tag: "n1-vless", Up: 200, Down: 300}}
	clients1 := []*xray.ClientTraffic{{Email: "shared@x", Up: 200, Down: 300}}
	if _, disabled, err := svc.AddAgentTrafficBatch(node1.Id, "batch-hk-001", traffics1, clients1); err != nil {
		t.Fatalf("first AddAgentTrafficBatch: %v", err)
	} else if disabled {
		t.Fatal("client should not be disabled at 500/1000")
	}

	if _, _, err := svc.AddAgentTrafficBatch(node1.Id, "batch-hk-001", traffics1, clients1); err != nil {
		t.Fatalf("duplicate AddAgentTrafficBatch: %v", err)
	}

	ct := readTraffic(t, db, "shared@x")
	if ct.Up != 200 || ct.Down != 300 {
		t.Fatalf("duplicate sample must be deduplicated, got up=%d down=%d", ct.Up, ct.Down)
	}
	var reloadedIb1 model.Inbound
	if err := db.First(&reloadedIb1, ib1.Id).Error; err != nil {
		t.Fatal(err)
	}
	if reloadedIb1.Up != 200 || reloadedIb1.Down != 300 {
		t.Fatalf("agent inbound counters mismatch: up=%d down=%d", reloadedIb1.Up, reloadedIb1.Down)
	}

	traffics2 := []*xray.Traffic{{IsInbound: true, Tag: "n2-vless", Up: 250, Down: 300}}
	clients2 := []*xray.ClientTraffic{{Email: "shared@x", Up: 250, Down: 300}}
	if _, disabled, err := svc.AddAgentTrafficBatch(node2.Id, "batch-jp-001", traffics2, clients2); err != nil {
		t.Fatalf("second node AddAgentTrafficBatch: %v", err)
	} else if !disabled {
		t.Fatal("expected client to be disabled once combined usage hit 1050/1000")
	}

	ctAfter := readTraffic(t, db, "shared@x")
	if ctAfter.Enable {
		t.Fatal("expected client_traffics.enable=false after exceeding global quota")
	}

	for _, nid := range []int{node1.Id, node2.Id} {
		var n model.Node
		if err := db.First(&n, nid).Error; err != nil {
			t.Fatal(err)
		}
		if !n.ConfigDirty || n.ConfigRev <= 1 {
			t.Fatalf("expected offline agent node %d to be marked config_dirty with incremented config_rev, got dirty=%v rev=%d", nid, n.ConfigDirty, n.ConfigRev)
		}
	}
}

func TestAgentOnlyClientAutoRenew(t *testing.T) {
	db := initTrafficTestDB(t)
	svc := &InboundService{}

	node := &model.Node{Name: "sg-1", Address: "sg1.example.com", Port: 443, Scheme: "https", Enable: true, Mode: "agent", AgentTokenHash: "hashsg", ConfigRev: 3}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}

	past := time.Now().Add(-24 * time.Hour).UnixMilli()
	clients := []model.Client{
		{Email: "renew-agent@x", ID: "22222222-2222-2222-2222-222222222222", SubID: "subrenew12345678", Enable: false, Reset: 30, ExpiryTime: past},
	}
	nid := node.Id
	ib := &model.Inbound{UserId: 1, NodeID: &nid, Tag: "n1-trojan", Enable: true, Port: 8443, Protocol: model.VLESS, Settings: clientsSettings(t, clients)}
	if err := db.Create(ib).Error; err != nil {
		t.Fatalf("create inbound: %v", err)
	}
	if err := svc.clientService.SyncInbound(nil, ib.Id, clients); err != nil {
		t.Fatalf("sync inbound: %v", err)
	}
	if err := db.Model(&model.ClientRecord{}).Where("email = ?", "renew-agent@x").UpdateColumn("manual_disabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&xray.ClientTraffic{
		InboundId:  ib.Id,
		Email:      "renew-agent@x",
		Enable:     false,
		Up:         500,
		Down:       500,
		Total:      1000,
		Reset:      30,
		ExpiryTime: past,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if _, count, err := svc.autoRenewClients(db); err != nil {
		t.Fatalf("autoRenewClients: %v", err)
	} else if count != 1 {
		t.Fatalf("renewed count = %d, want 1", count)
	}

	ct := readTraffic(t, db, "renew-agent@x")
	if !ct.Enable || ct.Up != 0 || ct.Down != 0 || ct.ExpiryTime <= time.Now().UnixMilli() {
		t.Fatalf("unexpected renewed traffic state: %+v", ct)
	}

	var updatedNode model.Node
	if err := db.First(&updatedNode, node.Id).Error; err != nil {
		t.Fatal(err)
	}
	if !updatedNode.ConfigDirty || updatedNode.ConfigRev != 4 {
		t.Fatalf("expected agent node marked dirty with config_rev=4, got dirty=%v rev=%d", updatedNode.ConfigDirty, updatedNode.ConfigRev)
	}
}
