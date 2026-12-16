package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func TestAlertServiceComputesAllP5AlertCategories(t *testing.T) {
	setupNodeQuotaTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}
	fwdSvc := &ForwardService{}
	alertSvc := &AlertService{}

	now := time.Now().UTC().Truncate(time.Second)
	nowMs := now.UnixMilli()

	offlineProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "IN-01",
		Address:     "203.0.113.51",
		PublicHost:  "in01.example.com",
		Role:        "landing",
		CountryCode: "IN",
		QuotaBytes:  1000,
		QuotaMode:   "both",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create offline node: %v", err)
	}
	offlineID := offlineProv.Node.Id
	if err := db.Model(&model.Node{}).Where("id = ?", offlineID).Updates(map[string]any{
		"status":    "offline",
		"period_up": 820,
	}).Error; err != nil {
		t.Fatalf("update offline node: %v", err)
	}

	syncErrProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "JP-22",
		Address:     "203.0.113.52",
		PublicHost:  "jp22.example.com",
		Role:        "relay",
		CountryCode: "JP",
		QuotaBytes:  1000,
		QuotaMode:   "both",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create sync-err node: %v", err)
	}
	syncErrID := syncErrProv.Node.Id
	if err := db.Model(&model.Node{}).Where("id = ?", syncErrID).Updates(map[string]any{
		"status":     "online",
		"xray_state": "running",
		"last_error": "invalid outbound json",
		"period_up":  960,
	}).Error; err != nil {
		t.Fatalf("update sync-err node: %v", err)
	}

	fullQuotaProv, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:        "SG-09",
		Address:     "203.0.113.53",
		PublicHost:  "sg09.example.com",
		Role:        "landing",
		CountryCode: "SG",
		QuotaBytes:  1000,
		QuotaMode:   "both",
		QuotaAction: "disable",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("create full-quota node: %v", err)
	}
	fullQuotaID := fullQuotaProv.Node.Id
	if err := db.Model(&model.Node{}).Where("id = ?", fullQuotaID).Updates(map[string]any{
		"status":         "online",
		"xray_state":     "running",
		"period_up":      1050,
		"quota_exceeded": true,
	}).Error; err != nil {
		t.Fatalf("update full-quota node: %v", err)
	}

	fwd, err := fwdSvc.Create(context.Background(), ForwardFormInput{
		RelayNodeID: syncErrID,
		ListenPort:  30012,
		Network:     "tcp,udp",
		TargetHost:  "sg09.example.com",
		TargetPort:  443,
		TotalBytes:  1000,
		ExpiryTime:  nowMs + 36*3600*1000,
	})
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}
	if err := db.Model(&model.Forward{}).Where("id = ?", fwd.Id).Updates(map[string]any{
		"up":   450,
		"down": 470,
	}).Error; err != nil {
		t.Fatalf("seed forward usage: %v", err)
	}
	for range 3 {
		RecordForwardProbes(syncErrID, []agentproto.ProbeResultItem{
			{ForwardID: fwd.Id, OK: false, LatencyMs: 0},
		})
	}

	expiringClient := &model.ClientRecord{
		Email:      "alice@example.com",
		Comment:    "主力订阅",
		SubID:      "subalice1",
		UUID:       "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		Enable:     true,
		ExpiryTime: nowMs + 48*3600*1000,
	}
	if err := db.Create(expiringClient).Error; err != nil {
		t.Fatalf("create expiring client: %v", err)
	}
	farFutureClient := &model.ClientRecord{
		Email:      "bob@example.com",
		SubID:      "subbob1",
		UUID:       "bbbbbbbb-cccc-dddd-eeee-ffffffffffff",
		Enable:     true,
		ExpiryTime: nowMs + 30*86400*1000,
	}
	if err := db.Create(farFutureClient).Error; err != nil {
		t.Fatalf("create far-future client: %v", err)
	}

	alerts, err := alertSvc.List(now)
	if err != nil {
		t.Fatalf("AlertService.List: %v", err)
	}

	byID := make(map[string]PanelAlert, len(alerts))
	seenWarn := false
	for _, a := range alerts {
		if a.Level == "warn" {
			seenWarn = true
		} else if a.Level == "danger" && seenWarn {
			t.Fatalf("expected all danger alerts sorted before warn alerts, got %+v", alerts)
		}
		byID[a.ID] = a
	}

	wantChecks := []struct {
		id       string
		level    string
		category string
		substr   string
	}{
		{id: "node-off-" + itoaTest(offlineID), level: "danger", category: "node", substr: "IN-01 当前处于离线状态"},
		{id: "node-quota-" + itoaTest(offlineID), level: "warn", category: "node", substr: "82%"},
		{id: "node-sync-" + itoaTest(syncErrID), level: "danger", category: "node", substr: "invalid outbound json"},
		{id: "node-quota-" + itoaTest(syncErrID), level: "danger", category: "node", substr: "96%"},
		{id: "node-quota-" + itoaTest(fullQuotaID), level: "danger", category: "node", substr: "已自动停用"},
		{id: "fwd-probe-" + itoaTest(fwd.Id), level: "danger", category: "probe", substr: "连续 3 次探测失败"},
		{id: "fwd-quota-" + itoaTest(fwd.Id), level: "warn", category: "forward", substr: "92%"},
		{id: "fwd-exp-" + itoaTest(fwd.Id), level: "warn", category: "forward", substr: "2 天内到期"},
		{id: "client-exp-" + itoaTest(expiringClient.Id), level: "warn", category: "client", substr: "alice@example.com"},
	}

	for _, wc := range wantChecks {
		t.Run(wc.id, func(t *testing.T) {
			got, ok := byID[wc.id]
			if !ok {
				t.Fatalf("missing alert %q in %+v", wc.id, alerts)
			}
			if got.Level != wc.level {
				t.Fatalf("alert %q level = %q, want %q", wc.id, got.Level, wc.level)
			}
			if got.Category != wc.category {
				t.Fatalf("alert %q category = %q, want %q", wc.id, got.Category, wc.category)
			}
			if !strings.Contains(got.Text, wc.substr) {
				t.Fatalf("alert %q text = %q, want substring %q", wc.id, got.Text, wc.substr)
			}
		})
	}

	if _, bad := byID["client-exp-"+itoaTest(farFutureClient.Id)]; bad {
		t.Fatalf("did not expect alert for client expiring in 30 days")
	}
}

func itoaTest(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
