package service

import (
	"context"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func setupNodeQuotaTestDB(t *testing.T) {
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

func TestNodePeriodTrafficUsedModes(t *testing.T) {
	cases := []struct {
		name string
		mode string
		up   int64
		down int64
		want int64
	}{
		{name: "both default", mode: "both", up: 300, down: 700, want: 1000},
		{name: "empty defaults to both", mode: "", up: 300, down: 700, want: 1000},
		{name: "out counts upload", mode: "out", up: 300, down: 700, want: 300},
		{name: "up alias counts upload", mode: "up", up: 300, down: 700, want: 300},
		{name: "down counts download", mode: "down", up: 300, down: 700, want: 700},
		{name: "max takes larger direction", mode: "max", up: 300, down: 700, want: 700},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := &model.Node{
				QuotaMode:  tc.mode,
				PeriodUp:   tc.up,
				PeriodDown: tc.down,
			}
			if got := n.PeriodTrafficUsed(); got != tc.want {
				t.Fatalf("PeriodTrafficUsed() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestNodeQuotaActionSuspendRestoreAndPeriodReset(t *testing.T) {
	setupNodeQuotaTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}
	fwdSvc := &ForwardService{}
	subSvc := &SubService{}

	const quotaLimit = int64(10 * 1024 * 1024 * 1024)

	relayProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:          "Relay-HK",
		Address:       "203.0.113.11",
		PublicHost:    "relay-hk.example.com",
		Role:          "relay",
		CountryCode:   "HK",
		QuotaBytes:    quotaLimit,
		QuotaMode:     "both",
		QuotaResetDay: 15,
		QuotaAction:   "alert",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create relay node: %v", err)
	}
	relayID := relayProv.Node.Id

	landingProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:          "Landing-JP",
		Address:       "198.51.100.22",
		PublicHost:    "landing-jp.example.com",
		Role:          "landing",
		CountryCode:   "JP",
		QuotaBytes:    quotaLimit,
		QuotaMode:     "out",
		QuotaResetDay: 10,
		QuotaAction:   "disable",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create landing node: %v", err)
	}
	landingID := landingProv.Node.Id

	clientRec := &model.ClientRecord{
		Email:    "quota-user@example.com",
		SubID:    "subquotatest1",
		UUID:     "11111111-2222-3333-4444-555555555555",
		Password: "secret",
		Enable:   true,
	}
	if err := db.Create(clientRec).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}

	landingIb := &model.Inbound{
		UserId:         1,
		NodeID:         &landingID,
		Tag:            "jp-vless-443",
		Remark:         "JP-Direct",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		Settings:       `{"clients":[{"id":"11111111-2222-3333-4444-555555555555","email":"quota-user@example.com","enable":true}],"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(landingIb).Error; err != nil {
		t.Fatalf("create landing inbound: %v", err)
	}
	if err := db.Create(&model.ClientInbound{
		ClientId:  clientRec.Id,
		InboundId: landingIb.Id,
	}).Error; err != nil {
		t.Fatalf("link client inbound: %v", err)
	}

	createdFwd, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID:     relayID,
		ListenPort:      31001,
		Network:         "tcp,udp",
		TargetInboundID: &landingIb.Id,
		Remark:          "HK-to-JP",
	})
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}

	t.Run("alert action does not suspend relay when over quota", func(t *testing.T) {
		if err := db.Model(&model.Node{}).Where("id = ?", relayID).Updates(map[string]any{
			"period_up":   quotaLimit,
			"period_down": quotaLimit,
		}).Error; err != nil {
			t.Fatalf("seed relay traffic: %v", err)
		}
		suspended, restored, err := nodeSvc.ReconcileNodeQuotas(context.Background())
		if err != nil {
			t.Fatalf("ReconcileNodeQuotas: %v", err)
		}
		if suspended != 0 || restored != 0 {
			t.Fatalf("got suspended=%d restored=%d, want 0/0", suspended, restored)
		}
		cfg, err := nodeSvc.BuildNodeXrayConfig(relayID)
		if err != nil {
			t.Fatalf("BuildNodeXrayConfig: %v", err)
		}
		if len(cfg.InboundConfigs) != 1 || cfg.InboundConfigs[0].Tag != createdFwd.InboundTag() {
			t.Fatalf("expected forward inbound still present, got %+v", cfg.InboundConfigs)
		}
	})

	t.Run("disable action suspends relay forwards probes and sub expansion", func(t *testing.T) {
		if _, err := nodeSvc.UpdateAgentNode(relayID, NodeFormInput{
			Name:          "Relay-HK",
			Address:       "203.0.113.11",
			PublicHost:    "relay-hk.example.com",
			Role:          "relay",
			CountryCode:   "HK",
			QuotaBytes:    quotaLimit,
			QuotaMode:     "both",
			QuotaResetDay: 15,
			QuotaAction:   "disable",
		}); err != nil {
			t.Fatalf("UpdateAgentNode to disable: %v", err)
		}
		relayRow, err := nodeSvc.GetById(relayID)
		if err != nil {
			t.Fatalf("GetById: %v", err)
		}
		if !relayRow.QuotaExceeded {
			t.Fatalf("expected relay QuotaExceeded=true")
		}
		cfg, err := nodeSvc.BuildNodeXrayConfig(relayID)
		if err != nil {
			t.Fatalf("BuildNodeXrayConfig: %v", err)
		}
		if len(cfg.InboundConfigs) != 0 {
			t.Fatalf("expected 0 inbounds on quota-suspended relay, got %d", len(cfg.InboundConfigs))
		}
		if probes := fwdSvc.BuildNodeProbeTargets(relayID); len(probes) != 0 {
			t.Fatalf("expected 0 probe targets on quota-suspended relay, got %d", len(probes))
		}
		subRes, err := subSvc.Resolve(clientRec.SubID, "panel.example.com")
		if err != nil {
			t.Fatalf("SubService.Resolve: %v", err)
		}
		decoded, _ := base64.StdEncoding.DecodeString(subRes.Body)
		bodyStr := string(decoded)
		if strings.Contains(bodyStr, "landing-jp.example.com:443") {
			t.Fatalf("expected direct landing link suppressed when relay forward is configured, got %q", bodyStr)
		}
		if strings.Contains(bodyStr, "relay-hk.example.com:31001") {
			t.Fatalf("expected suspended relay link omitted, got %q", bodyStr)
		}
	})

	t.Run("disable action on out-mode landing suspends only when period_up reaches quota", func(t *testing.T) {
		if err := db.Model(&model.Node{}).Where("id = ?", landingID).Updates(map[string]any{
			"period_up":   quotaLimit / 2,
			"period_down": quotaLimit * 3,
		}).Error; err != nil {
			t.Fatalf("seed landing traffic below out quota: %v", err)
		}
		suspended, _, err := nodeSvc.ReconcileNodeQuotas(context.Background())
		if err != nil {
			t.Fatalf("ReconcileNodeQuotas: %v", err)
		}
		if suspended != 0 {
			t.Fatalf("expected landing not suspended when only period_down exceeds out-mode quota")
		}

		if err := db.Model(&model.Node{}).Where("id = ?", landingID).Update("period_up", quotaLimit).Error; err != nil {
			t.Fatalf("seed landing period_up to quota: %v", err)
		}
		suspended, _, err = nodeSvc.ReconcileNodeQuotas(context.Background())
		if err != nil {
			t.Fatalf("ReconcileNodeQuotas: %v", err)
		}
		if suspended != 1 {
			t.Fatalf("expected 1 newly suspended landing node, got %d", suspended)
		}
		cfg, err := nodeSvc.BuildNodeXrayConfig(landingID)
		if err != nil {
			t.Fatalf("BuildNodeXrayConfig: %v", err)
		}
		if len(cfg.InboundConfigs) != 0 {
			t.Fatalf("expected 0 inbounds on suspended landing node, got %d", len(cfg.InboundConfigs))
		}
		subRes, err := subSvc.Resolve(clientRec.SubID, "panel.example.com")
		if err != nil {
			t.Fatalf("SubService.Resolve: %v", err)
		}
		if subRes.Body != "" {
			t.Fatalf("expected empty subscription body when landing node is quota-suspended, got %q", subRes.Body)
		}
	})

	t.Run("period reset clears traffic restores quota_exceeded and is idempotent within cycle", func(t *testing.T) {
		prevMonth := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
		if err := db.Model(&model.Node{}).Where("id IN ?", []int{relayID, landingID}).
			Update("period_start", prevMonth.Unix()).Error; err != nil {
			t.Fatalf("set period_start: %v", err)
		}

		dec12 := time.Date(2026, 12, 12, 0, 5, 0, 0, time.UTC)
		resetCount, restoredCount, err := nodeSvc.ResetDueNodePeriods(context.Background(), dec12)
		if err != nil {
			t.Fatalf("ResetDueNodePeriods on Dec 12: %v", err)
		}
		if resetCount != 1 || restoredCount != 1 {
			t.Fatalf("Dec 12 reset=%d restored=%d, want 1/1 (landing resetDay=10)", resetCount, restoredCount)
		}

		landingAfter, _ := nodeSvc.GetById(landingID)
		if landingAfter.QuotaExceeded || landingAfter.PeriodUp != 0 || landingAfter.PeriodDown != 0 {
			t.Fatalf("expected landing node reset & restored, got %+v", landingAfter)
		}
		relayStill, _ := nodeSvc.GetById(relayID)
		if !relayStill.QuotaExceeded {
			t.Fatalf("expected relay (resetDay=15) not yet reset on Dec 12")
		}

		if err := db.Model(&model.Node{}).Where("id = ?", landingID).Update("period_up", 12345).Error; err != nil {
			t.Fatalf("add post-reset traffic: %v", err)
		}
		resetAgain, _, err := nodeSvc.ResetDueNodePeriods(context.Background(), dec12.Add(time.Hour))
		if err != nil {
			t.Fatalf("second ResetDueNodePeriods: %v", err)
		}
		if resetAgain != 0 {
			t.Fatalf("expected idempotent 0 resets in same cycle, got %d", resetAgain)
		}
		landingCheck, _ := nodeSvc.GetById(landingID)
		if landingCheck.PeriodUp != 12345 {
			t.Fatalf("expected post-reset traffic preserved, got %d", landingCheck.PeriodUp)
		}

		dec15 := time.Date(2026, 12, 15, 0, 5, 0, 0, time.UTC)
		resetRelay, restoredRelay, err := nodeSvc.ResetDueNodePeriods(context.Background(), dec15)
		if err != nil {
			t.Fatalf("ResetDueNodePeriods on Dec 15: %v", err)
		}
		if resetRelay != 1 || restoredRelay != 1 {
			t.Fatalf("Dec 15 reset=%d restored=%d, want 1/1 (relay resetDay=15)", resetRelay, restoredRelay)
		}
		subRes, err := subSvc.Resolve(clientRec.SubID, "panel.example.com")
		if err != nil {
			t.Fatalf("SubService.Resolve after both restored: %v", err)
		}
		decoded, _ := base64.StdEncoding.DecodeString(subRes.Body)
		bodyStr := string(decoded)
		if strings.Contains(bodyStr, "landing-jp.example.com:443") || !strings.Contains(bodyStr, "relay-hk.example.com:31001") {
			t.Fatalf("expected relay link restored and direct landing link suppressed, got %q", bodyStr)
		}
	})

	t.Run("manual ResetNodePeriodTraffic clears counters and lifts suspension", func(t *testing.T) {
		if err := db.Model(&model.Node{}).Where("id = ?", relayID).Updates(map[string]any{
			"period_up":      quotaLimit,
			"quota_exceeded": true,
		}).Error; err != nil {
			t.Fatalf("re-suspend relay: %v", err)
		}
		updated, err := nodeSvc.ResetNodePeriodTraffic(context.Background(), relayID)
		if err != nil {
			t.Fatalf("ResetNodePeriodTraffic: %v", err)
		}
		if updated.QuotaExceeded || updated.PeriodUp != 0 || updated.PeriodDown != 0 {
			t.Fatalf("expected cleared period traffic and QuotaExceeded=false, got %+v", updated)
		}
	})
}
