package service

import (
	"encoding/base64"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func TestForwardChainUnifiedTraversalAndSingleTableQuery(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	db := database.GetDB()
	var forwardsQueries atomic.Int32
	const cbName = "test:count_forwards_queries"
	if err := db.Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "forwards" {
			forwardsQueries.Add(1)
		}
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(cbName) })

	createNode := func(name, host string) *model.Node {
		t.Helper()
		n := &model.Node{
			Name:           name,
			Mode:           "agent",
			Role:           "both",
			Enable:         true,
			PublicHost:     host,
			Address:        host,
			Port:           443,
			Scheme:         "https",
			BasePath:       "/",
			Status:         "online",
			AgentTokenHash: agentproto.HashToken("tok-" + name),
		}
		if err := db.Create(n).Error; err != nil {
			t.Fatalf("create node %s: %v", name, err)
		}
		return n
	}

	relayA := createNode("入口A", "198.51.100.11")
	relayB := createNode("中继B", "198.51.100.12")
	landingC := createNode("落地C", "198.51.100.13")

	clientUUID := "11111111-2222-3333-4444-555555555555"
	ib := &model.Inbound{
		UserId:         1,
		NodeID:         &landingC.Id,
		Remark:         "C-VLESS",
		Enable:         true,
		Listen:         "0.0.0.0",
		Port:           44333,
		Protocol:       model.VLESS,
		Tag:            "inbound-44333",
		Settings:       `{"clients":[{"id":"` + clientUUID + `","email":"chainuser@example.com","enable":true}],"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(ib).Error; err != nil {
		t.Fatalf("create inbound: %v", err)
	}
	clientRec := &model.ClientRecord{
		Email:  "chainuser@example.com",
		Enable: true,
		SubID:  "subchain1",
		UUID:   clientUUID,
	}
	if err := db.Create(clientRec).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}
	if err := db.Create(&model.ClientInbound{ClientId: clientRec.Id, InboundId: ib.Id}).Error; err != nil {
		t.Fatalf("attach client: %v", err)
	}

	hop2 := &model.Forward{
		Remark:          "B到C",
		Enable:          true,
		RelayNodeID:     relayB.Id,
		ListenPort:      22002,
		Network:         "tcp,udp",
		TargetInboundID: &ib.Id,
		TargetHost:      landingC.PublicHost,
		TargetPort:      ib.Port,
	}
	if err := db.Create(hop2).Error; err != nil {
		t.Fatalf("create hop2: %v", err)
	}
	hop1 := &model.Forward{
		Remark:          "A到B",
		Enable:          true,
		RelayNodeID:     relayA.Id,
		ListenPort:      22001,
		Network:         "tcp,udp",
		TargetForwardID: &hop2.Id,
		TargetHost:      relayB.PublicHost,
		TargetPort:      hop2.ListenPort,
	}
	if err := db.Create(hop1).Error; err != nil {
		t.Fatalf("create hop1: %v", err)
	}

	svc := &ForwardService{}

	t.Run("unfiltered List queries forwards table only once", func(t *testing.T) {
		forwardsQueries.Store(0)
		list, err := svc.List(ForwardListFilter{})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if got := forwardsQueries.Load(); got != 1 {
			t.Fatalf("expected exactly 1 SELECT on forwards table for unfiltered List, got %d", got)
		}
		var enrichedHop1 *model.Forward
		for _, item := range list {
			if item.Id == hop1.Id {
				enrichedHop1 = item
				break
			}
		}
		if enrichedHop1 == nil {
			t.Fatalf("hop1 missing from List result")
		}
		if enrichedHop1.TerminalInboundID != ib.Id || enrichedHop1.TerminalNodeID != landingC.Id {
			t.Fatalf("unexpected terminal resolution: inbound=%d node=%d", enrichedHop1.TerminalInboundID, enrichedHop1.TerminalNodeID)
		}
		if enrichedHop1.ChainDisplay != "入口A → 中继B → 落地C" {
			t.Fatalf("unexpected ChainDisplay %q", enrichedHop1.ChainDisplay)
		}
	})

	t.Run("filtered List and GetByID resolve missing downstream hops", func(t *testing.T) {
		filtered, err := svc.List(ForwardListFilter{RelayNodeID: relayA.Id})
		if err != nil {
			t.Fatalf("filtered List: %v", err)
		}
		if len(filtered) != 1 || filtered[0].TerminalInboundID != ib.Id {
			t.Fatalf("filtered List failed to resolve downstream terminal inbound: %+v", filtered)
		}
		single, err := svc.GetByID(hop1.Id)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if single.ChainDisplay != "入口A → 中继B → 落地C" {
			t.Fatalf("GetByID ChainDisplay = %q", single.ChainDisplay)
		}
	})

	t.Run("GetShareLinks and SubService handle multi-hop and reject cycles", func(t *testing.T) {
		links, err := svc.GetShareLinks(hop1.Id, "panel.example.com")
		if err != nil {
			t.Fatalf("GetShareLinks: %v", err)
		}
		if len(links) != 1 || !strings.Contains(links[0].Link, "198.51.100.11:22001") {
			t.Fatalf("expected share link via entry hop 198.51.100.11:22001, got %+v", links)
		}

		cycA := &model.Forward{
			Remark:      "环路A",
			Enable:      true,
			RelayNodeID: relayA.Id,
			ListenPort:  23001,
			Network:     "tcp,udp",
			TargetHost:  relayB.PublicHost,
			TargetPort:  23002,
		}
		if err := db.Create(cycA).Error; err != nil {
			t.Fatalf("create cycA: %v", err)
		}
		cycB := &model.Forward{
			Remark:          "环路B",
			Enable:          true,
			RelayNodeID:     relayB.Id,
			ListenPort:      23002,
			Network:         "tcp,udp",
			TargetForwardID: &cycA.Id,
			TargetHost:      relayA.PublicHost,
			TargetPort:      23001,
		}
		if err := db.Create(cycB).Error; err != nil {
			t.Fatalf("create cycB: %v", err)
		}
		if err := db.Model(&model.Forward{}).Where("id = ?", cycA.Id).Update("target_forward_id", cycB.Id).Error; err != nil {
			t.Fatalf("close cycle: %v", err)
		}

		gotCyc, err := svc.GetByID(cycA.Id)
		if err != nil {
			t.Fatalf("GetByID(cycA): %v", err)
		}
		if gotCyc.UpstreamBrokenReason != "转发链路存在环路" {
			t.Fatalf("expected cycle broken reason, got %q", gotCyc.UpstreamBrokenReason)
		}
		cycLinks, err := svc.GetShareLinks(cycA.Id, "panel.example.com")
		if err != nil {
			t.Fatalf("GetShareLinks(cycA): %v", err)
		}
		if len(cycLinks) != 0 {
			t.Fatalf("expected 0 share links for cyclic chain, got %d", len(cycLinks))
		}

		subRes, err := (&SubService{}).Resolve("subchain1", "panel.example.com")
		if err != nil {
			t.Fatalf("SubService.Resolve: %v", err)
		}
		rawSub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(subRes.Body))
		if err != nil {
			t.Fatalf("decode SubResult.Body: %v", err)
		}
		subLines := strings.Split(strings.TrimSpace(string(rawSub)), "\n")
		if len(subLines) != 1 || !strings.Contains(subLines[0], "198.51.100.11:22001") {
			t.Fatalf("expected SubService to emit 1 valid entry chain link and skip cycle, got %v", subLines)
		}
	})
}
