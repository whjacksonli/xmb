package service

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/web/runtime"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func TestClientLeavingARunningInboundQueuesTheSessionDrop(t *testing.T) {
	const email = "leaving@example.com"
	const vlessClient = `{"email":"` + email + `","id":"5f2eb9d6-3a2f-4a55-9812-6ea1e2f7a555","enable":true}`

	for _, tc := range []struct {
		name     string
		protocol model.Protocol
		settings string
		setting  bool
		leave    func(*testing.T, *InboundService, *ClientService, *model.Inbound) error
		want     bool
	}{
		{
			"delete", model.VLESS, `{"clients":[` + vlessClient + `]}`, true,
			func(_ *testing.T, inboundSvc *InboundService, clientSvc *ClientService, ib *model.Inbound) error {
				_, err := clientSvc.DelInboundClientByEmail(inboundSvc, ib.Id, email, false, true)
				return err
			}, true,
		},
		{
			"bulk disable", model.VLESS, `{"clients":[` + vlessClient + `]}`, true,
			func(_ *testing.T, inboundSvc *InboundService, clientSvc *ClientService, _ *model.Inbound) error {
				_, _, err := clientSvc.BulkSetEnable(inboundSvc, []string{email}, false)
				return err
			}, true,
		},
		{
			"detach", model.VLESS, `{"clients":[` + vlessClient + `]}`, true,
			func(_ *testing.T, inboundSvc *InboundService, clientSvc *ClientService, ib *model.Inbound) error {
				_, err := clientSvc.DetachByEmail(inboundSvc, ib.Id, email)
				return err
			}, true,
		},
		{
			"bulk delete", model.VLESS, `{"clients":[` + vlessClient + `]}`, true,
			func(_ *testing.T, inboundSvc *InboundService, clientSvc *ClientService, _ *model.Inbound) error {
				_, _, err := clientSvc.BulkDelete(inboundSvc, []string{email}, false)
				return err
			}, true,
		},
		{
			"setting off", model.VLESS, `{"clients":[` + vlessClient + `]}`, false,
			func(_ *testing.T, inboundSvc *InboundService, clientSvc *ClientService, _ *model.Inbound) error {
				_, _, err := clientSvc.SetClientEnableByEmail(inboundSvc, email, false)
				return err
			}, false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupBulkDB(t)
			if err := (&SettingService{}).SetRestartXrayOnClientDisable(tc.setting); err != nil {
				t.Fatal(err)
			}
			wasQueued := pendingXraySessionDrop.Swap(false)
			t.Cleanup(func() { pendingXraySessionDrop.Store(wasQueued) })

			prevMgr := runtime.GetManager()
			mgr := runtime.NewManager(runtime.LocalDeps{APIPort: func() int { return 0 }, SetNeedRestart: func() {}})
			mgr.SetLocalRuntimeOverride(&fakeNodeRuntime{})
			runtime.SetManager(mgr)
			t.Cleanup(func() { runtime.SetManager(prevMgr) })

			inbound := mkInbound(t, 50056, tc.protocol, tc.settings)
			inbound.Listen = "127.0.0.1"
			inbound.StreamSettings = `{"network":"tcp"}`
			if err := database.GetDB().Save(inbound).Error; err != nil {
				t.Fatal(err)
			}

			inboundSvc, clientSvc := InboundService{}, ClientService{}
			clients, err := inboundSvc.GetClients(inbound)
			if err != nil {
				t.Fatalf("GetClients: %v", err)
			}
			if err := clientSvc.SyncInbound(nil, inbound.Id, clients); err != nil {
				t.Fatalf("SyncInbound: %v", err)
			}
			if err := database.GetDB().Create(&xray.ClientTraffic{InboundId: inbound.Id, Email: email, Enable: true}).Error; err != nil {
				t.Fatalf("seed traffic: %v", err)
			}

			if err := tc.leave(t, &inboundSvc, &clientSvc, inbound); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if got := pendingXraySessionDrop.Load(); got != tc.want {
				t.Fatalf("session drop queued = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAddInboundRefusesClientNamesTheClientAPIRefuses(t *testing.T) {
	for i, tc := range []struct {
		email, subID, want string
	}{
		{".", "", "client email cannot be . or .."},
		{"..", "", "client email cannot be . or .."},
		{"a/b", "", "client email contains an invalid character: a/b"},
		{"ok@x", "sub one", "client subId contains an invalid character: sub one"},
	} {
		t.Run(tc.email+"|"+tc.subID, func(t *testing.T) {
			setupBulkDB(t)
			ib := &model.Inbound{
				UserId:         1,
				Tag:            "in-bad-name",
				Port:           7101 + i,
				Enable:         true,
				Protocol:       model.VLESS,
				Settings:       clientsSettings(t, []model.Client{{Email: tc.email, SubID: tc.subID, ID: "11111111-1111-1111-1111-111111111111", Enable: true}}),
				StreamSettings: `{"network":"tcp","security":"none"}`,
			}
			_, _, err := (&InboundService{}).AddInbound(ib)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("AddInbound(%q, %q) err = %v, want substring %q", tc.email, tc.subID, err, tc.want)
			}
		})
	}
}

func TestUpdate_NoInbound_SyncsEnforcementRow(t *testing.T) {
	setupBulkDB(t)
	svc := &ClientService{}
	inboundSvc := &InboundService{}

	const email = "noib-enforcement@x"
	rec := &model.ClientRecord{
		Email:      email,
		UUID:       "11111111-1111-1111-1111-111111111111",
		SubID:      email,
		TotalGB:    5,
		ExpiryTime: 1000,
		Reset:      1,
		Enable:     true,
	}
	if err := database.GetDB().Create(rec).Error; err != nil {
		t.Fatalf("create record: %v", err)
	}
	if err := database.GetDB().Create(&xray.ClientTraffic{
		InboundId:  999,
		Email:      email,
		Enable:     true,
		Up:         123,
		Down:       456,
		ExpiryTime: 1000,
		Total:      5,
		Reset:      1,
	}).Error; err != nil {
		t.Fatalf("create client_traffics row: %v", err)
	}

	updated := rec.ToClient()
	updated.Enable = false
	updated.ExpiryTime = 1700000000
	updated.TotalGB = 10
	updated.Reset = 0
	if _, err := svc.Update(inboundSvc, rec.Id, *updated); err != nil {
		t.Fatalf("Update: %v", err)
	}

	var stat xray.ClientTraffic
	if err := database.GetDB().Where("email = ?", email).First(&stat).Error; err != nil {
		t.Fatalf("read client_traffics: %v", err)
	}
	if stat.Enable || stat.ExpiryTime != 1700000000 || stat.Total != 10 || stat.Reset != 0 || stat.Up != 123 || stat.Down != 456 {
		t.Fatalf("unexpected client_traffics row: %+v", stat)
	}
}

func TestExportPostgresDBGivesUpOnAStalledServer(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the fake pg_dump is a POSIX shell script")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pg_dump"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XUI_DB_DSN", "postgres://xui:secret@127.0.0.1:5432/xui?sslmode=disable")
	prev := pgDumpTimeout
	pgDumpTimeout = 300 * time.Millisecond
	t.Cleanup(func() { pgDumpTimeout = prev })

	start := time.Now()
	_, err := (&ServerService{}).exportPostgresDB()
	if err == nil || !strings.Contains(err.Error(), "pg_dump did not finish within 300ms") {
		t.Fatalf("exportPostgresDB() error = %v, want timeout", err)
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Fatalf("exportPostgresDB() returned after %v", took)
	}
}
