package service

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func TestSubServiceResolveMultiNodeAndUserinfo(t *testing.T) {
	db := initTrafficTestDB(t)
	inboundSvc := &InboundService{}
	subSvc := &SubService{}

	node := &model.Node{
		Name:           "hk-edge",
		Address:        "hk.example.com",
		Port:           443,
		Scheme:         "https",
		Enable:         true,
		Mode:           "agent",
		AgentTokenHash: "hash-hk",
	}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}

	futureMs := time.Now().Add(7 * 24 * time.Hour).UnixMilli()
	clients := []model.Client{
		{
			Email:      "subuser@x",
			ID:         "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			Password:   "trojan-pass-123",
			SubID:      "mysubtoken123456",
			Flow:       "xtls-rprx-vision",
			TotalGB:    10737418240,
			ExpiryTime: futureMs,
			Enable:     true,
		},
	}
	settingsJSON := clientsSettings(t, clients)

	localIb := &model.Inbound{
		UserId:         1,
		Tag:            "master-vless",
		Remark:         "Master-VLESS",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		SubSortIndex:   1,
		Settings:       `{"clients":` + extractClientsArrayJSON(t, settingsJSON) + `,"decryption":"none","encryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"reality","realitySettings":{"serverNames":["www.microsoft.com"],"shortIds":["abcd"],"settings":{"publicKey":"testPubKey123","fingerprint":"chrome","spiderX":"/"}}}`,
	}
	if err := db.Create(localIb).Error; err != nil {
		t.Fatalf("create local inbound: %v", err)
	}

	nid := node.Id
	agentIb := &model.Inbound{
		UserId:         1,
		NodeID:         &nid,
		Tag:            "n1-trojan",
		Remark:         "HK-Trojan",
		Enable:         true,
		Port:           8443,
		Protocol:       model.Trojan,
		SubSortIndex:   2,
		Settings:       settingsJSON,
		StreamSettings: `{"network":"ws","security":"tls","wsSettings":{"path":"/ws","host":"hk.example.com"},"tlsSettings":{"serverName":"hk.example.com","alpn":["h2","http/1.1"],"settings":{"fingerprint":"chrome"}}}`,
	}
	if err := db.Create(agentIb).Error; err != nil {
		t.Fatalf("create agent inbound: %v", err)
	}

	if err := inboundSvc.clientService.SyncInbound(nil, localIb.Id, clients); err != nil {
		t.Fatalf("sync local inbound: %v", err)
	}
	if err := inboundSvc.clientService.SyncInbound(nil, agentIb.Id, clients); err != nil {
		t.Fatalf("sync agent inbound: %v", err)
	}
	if err := db.Create(&xray.ClientTraffic{
		InboundId:  localIb.Id,
		Email:      "subuser@x",
		Enable:     true,
		Up:         1024,
		Down:       2048,
		Total:      10737418240,
		ExpiryTime: futureMs,
	}).Error; err != nil {
		t.Fatal(err)
	}

	res, err := subSvc.Resolve("mysubtoken123456", "master.example.com:2053")
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if !strings.Contains(res.UserInfo, "upload=1024; download=2048; total=10737418240; expire=") {
		t.Fatalf("unexpected UserInfo header: %q", res.UserInfo)
	}

	decoded, err := base64.StdEncoding.DecodeString(res.Body)
	if err != nil {
		t.Fatalf("Base64 decode failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(decoded)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 subscription URIs, got %d: %q", len(lines), string(decoded))
	}
	if !strings.HasPrefix(lines[0], "vless://aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee@master.example.com:443?") || !strings.HasSuffix(lines[0], "#Master-VLESS") {
		t.Fatalf("unexpected local VLESS URI: %s", lines[0])
	}
	if !strings.Contains(lines[0], "flow=xtls-rprx-vision") || !strings.Contains(lines[0], "pbk=testPubKey123") {
		t.Fatalf("missing reality/flow params in VLESS URI: %s", lines[0])
	}
	if !strings.HasPrefix(lines[1], "trojan://trojan-pass-123@hk.example.com:8443?") || !strings.HasSuffix(lines[1], "#HK-Trojan") {
		t.Fatalf("unexpected agent Trojan URI: %s", lines[1])
	}

	if _, err := subSvc.Resolve("nonexistent-token", "master.example.com"); !IsSubNotFound(err) {
		t.Fatalf("expected IsSubNotFound for unknown token, got %v", err)
	}
}

func TestSubServiceFailsClosedOnDependencyQueryErrorsAndAllowsDirectWhenNoForwardsExist(t *testing.T) {
	db := initTrafficTestDB(t)
	inboundSvc := &InboundService{}
	clientSvc := &ClientService{}
	fwdSvc := &ForwardService{}
	subSvc := &SubService{}

	relayNode := &model.Node{
		Name:       "HK-Entry",
		Address:    "hk-entry.example.com",
		PublicHost: "hk-entry.example.com",
		Enable:     true,
		Mode:       "agent",
	}
	landingNode := &model.Node{
		Name:       "JP-Secret-Landing",
		Address:    "jp-secret-direct.example.com",
		PublicHost: "jp-secret-direct.example.com",
		Enable:     true,
		Mode:       "agent",
	}
	if err := db.Create(relayNode).Error; err != nil {
		t.Fatalf("create relay node: %v", err)
	}
	if err := db.Create(landingNode).Error; err != nil {
		t.Fatalf("create landing node: %v", err)
	}

	clients := []model.Client{
		{
			Email:      "protected@x",
			ID:         "11111111-2222-3333-4444-555555555555",
			SubID:      "protectedsub1234",
			Flow:       "xtls-rprx-vision",
			TotalGB:    0,
			ExpiryTime: 0,
			Enable:     true,
		},
	}
	landingNID := landingNode.Id
	landingIb := &model.Inbound{
		UserId:         1,
		NodeID:         &landingNID,
		Tag:            "jp-vless",
		Remark:         "JP-Direct",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		SubSortIndex:   1,
		Settings:       `{"clients":` + extractClientsArrayJSON(t, clientsSettings(t, clients)) + `,"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(landingIb).Error; err != nil {
		t.Fatalf("create landing inbound: %v", err)
	}
	if err := inboundSvc.clientService.SyncInbound(nil, landingIb.Id, clients); err != nil {
		t.Fatalf("sync landing inbound: %v", err)
	}
	if err := clientSvc.SetExternalLinksByEmail("protected@x", []ExternalLinkInput{
		{Kind: "link", Value: "vless://11111111-2222-3333-4444-555555555555@ext.example.com:443?security=none#ExtNode", Remark: "ExtNode"},
	}); err != nil {
		t.Fatalf("SetExternalLinksByEmail: %v", err)
	}

	ibID := landingIb.Id
	createdFwd, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relayNode.Id,
		ListenPort:      31001,
		Network:         "tcp,udp",
		TargetInboundID: &ibID,
		Remark:          "HK-to-JP",
	})
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}

	baselineRes, err := subSvc.Resolve("protectedsub1234", "panel.example.com:2053")
	if err != nil {
		t.Fatalf("baseline Resolve: %v", err)
	}
	baselineDecoded, _ := base64.StdEncoding.DecodeString(baselineRes.Body)
	if strings.Contains(string(baselineDecoded), "jp-secret-direct.example.com") {
		t.Fatalf("baseline subscription leaked direct landing host: %s", string(baselineDecoded))
	}
	if !strings.Contains(string(baselineDecoded), "hk-entry.example.com:31001") {
		t.Fatalf("baseline subscription missing relay host: %s", string(baselineDecoded))
	}

	for _, table := range []string{"forwards", "nodes", "client_external_links"} {
		t.Run("query failure on "+table+" returns non-404 error instead of partial or direct links", func(t *testing.T) {
			cbName := "test:fail_sub_query_" + table
			injectedErr := errors.New("injected db query error on " + table)
			if err := db.Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == table {
					_ = tx.AddError(injectedErr)
				}
			}); err != nil {
				t.Fatalf("register query callback: %v", err)
			}
			defer func() {
				_ = db.Callback().Query().Remove(cbName)
			}()

			if res, rErr := subSvc.Resolve("protectedsub1234", "panel.example.com:2053"); !errors.Is(rErr, injectedErr) {
				t.Fatalf("expected injected error on %s, got res=%+v err=%v", table, res, rErr)
			} else if IsSubNotFound(rErr) {
				t.Fatalf("DB failure on %s must not be classified as 404 not found", table)
			}

			if items, pErr := subSvc.PreviewByEmail("protected@x", "panel.example.com:2053"); !errors.Is(pErr, injectedErr) {
				t.Fatalf("expected PreviewByEmail to fail on %s error, got items=%+v err=%v", table, items, pErr)
			}
		})
	}

	t.Run("genuinely empty forwards outputs direct landing link normally", func(t *testing.T) {
		if err := fwdSvc.Delete(context.Background(), createdFwd.Id); err != nil {
			t.Fatalf("delete forward: %v", err)
		}
		directRes, err := subSvc.Resolve("protectedsub1234", "panel.example.com:2053")
		if err != nil {
			t.Fatalf("Resolve without forwards: %v", err)
		}
		directDecoded, _ := base64.StdEncoding.DecodeString(directRes.Body)
		if !strings.Contains(string(directDecoded), "jp-secret-direct.example.com:443") {
			t.Fatalf("expected direct landing host when no forwards exist, got: %s", string(directDecoded))
		}
	})
}

func extractClientsArrayJSON(t *testing.T, settingsJSON string) string {
	t.Helper()
	idx := strings.Index(settingsJSON, "[")
	end := strings.LastIndex(settingsJSON, "]")
	if idx < 0 || end < idx {
		t.Fatalf("invalid settings JSON: %s", settingsJSON)
	}
	return settingsJSON[idx : end+1]
}
