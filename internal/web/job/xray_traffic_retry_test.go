package job

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	stats "github.com/xtls/xray-core/app/stats/command"
	"google.golang.org/grpc"
	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

type trafficRetryStats struct {
	stats.UnimplementedStatsServiceServer
	counter atomic.Int64
}

func (s *trafficRetryStats) QueryStats(_ context.Context, req *stats.QueryStatsRequest) (*stats.QueryStatsResponse, error) {
	keys := map[string]string{"inbound>>>": "retry-in", "outbound>>>": "retry-out", "user>>>": "retry@example"}
	value := s.counter.Load()
	name := req.Pattern + keys[req.Pattern] + ">>>traffic>>>"
	return &stats.QueryStatsResponse{Stat: []*stats.Stat{
		{Name: name + "uplink", Value: value},
		{Name: name + "downlink", Value: 2 * value},
	}}, nil
}

func startTrafficRetryStats(t *testing.T) (*trafficRetryStats, *grpc.Server, int) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	fake := new(trafficRetryStats)
	stats.RegisterStatsServiceServer(server, fake)
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)
	return fake, server, lis.Addr().(*net.TCPAddr).Port
}

func TestXrayTrafficPollRetriesRolledBackSample(t *testing.T) {
	setupIntegrationDB(t)
	db := database.GetDB()
	ib := model.Inbound{Tag: "retry-in", Protocol: model.VLESS, Enable: true, Settings: "{}"}
	if err := db.Create(&ib).Error; err != nil {
		t.Fatal(err)
	}
	ct := xray.ClientTraffic{Email: "retry@example", InboundId: ib.Id, Enable: true}
	if err := db.Create(&ct).Error; err != nil {
		t.Fatal(err)
	}

	fake, server, port := startTrafficRetryStats(t)
	api := new(xray.XrayAPI)
	if err := api.Init(port); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	j := NewXrayTrafficJob()
	poll := func(counter int64) bool {
		fake.counter.Store(counter)
		sample, _, _ := j.pollTraffic(api.GetTraffic)
		return sample != nil
	}

	assertTotals := func(t *testing.T, up int64) {
		t.Helper()
		var inbound model.Inbound
		var client xray.ClientTraffic
		var outbound model.OutboundTraffics
		if err := db.First(&inbound, ib.Id).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.First(&client, ct.Id).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Where("tag = ?", "retry-out").Find(&outbound).Error; err != nil {
			t.Fatal(err)
		}
		got := [6]int64{inbound.Up, inbound.Down, client.Up, client.Down, outbound.Up, outbound.Down}
		if want := [6]int64{up, 2 * up, up, 2 * up, up, 2 * up}; got != want {
			t.Errorf("inbound/client/outbound counters = %v, want %v", got, want)
		}
	}

	poll(200)
	assertTotals(t, 0)
	const fail = "test:rollback_xray_sample"
	blocked := false
	callback := db.Callback().Raw()
	if err := callback.Before("gorm:raw").Register(fail, func(tx *gorm.DB) {
		if strings.HasPrefix(tx.Statement.SQL.String(), "UPDATE client_traffics SET up =") {
			blocked = true
			_ = tx.AddError(errors.New("injected client traffic write failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	poll(300)
	if !blocked {
		t.Fatal("failure injection did not reach the traffic write")
	}
	assertTotals(t, 0)
	if err := callback.Remove(fail); err != nil {
		t.Fatal(err)
	}

	api.Close()
	if !poll(300) {
		t.Fatal("pending sample did not commit while the collector was unavailable")
	}
	assertTotals(t, 100)
	if err := api.Init(port); err != nil {
		t.Fatal(err)
	}
	poll(300)
	assertTotals(t, 100)
	api.Close()
	server.Stop()
	fake, _, port = startTrafficRetryStats(t)
	if err := api.Init(port); err != nil {
		t.Fatal(err)
	}
	poll(30)
	assertTotals(t, 130)
	poll(40)
	assertTotals(t, 140)
}

func TestXrayTrafficRunFinishesCommittedSampleWhileStopped(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", dir)
	if err := database.InitDB(filepath.Join(dir, "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	db := database.GetDB()
	client := xray.ClientTraffic{Email: "offline@example.test", Enable: true, Total: 10}
	if err := db.Create(&client).Error; err != nil {
		t.Fatal(err)
	}

	j := NewXrayTrafficJob()
	if err := j.settingService.SetRestartXrayOnClientDisable(true); err != nil {
		t.Fatal(err)
	}
	wasRestartPending := j.xrayService.IsNeedRestartAndSetFalse()
	t.Cleanup(func() {
		j.xrayService.IsNeedRestartAndSetFalse()
		if wasRestartPending {
			j.xrayService.SetToNeedRestart()
		}
	})
	j.pending = &xrayTrafficSample{id: "offline-sample", clients: []*xray.ClientTraffic{{Email: client.Email, Up: 10}}}

	j.Run()
	j.Run()
	if err := db.First(&client, client.Id).Error; err != nil {
		t.Fatal(err)
	}
	if client.Up != 10 || client.Enable {
		t.Errorf("stored client has up=%d enabled=%t, want up=10 enabled=false", client.Up, client.Enable)
	}
	if !j.xrayService.IsNeedRestartAndSetFalse() {
		t.Error("restart was not queued after disabling a client with Xray stopped")
	}
}

func TestSplitMovedClientTraffics(t *testing.T) {
	moved, emails, active := splitMovedClientTraffics([]*xray.ClientTraffic{
		{Email: "a@x"},
		{Email: "b@x", Up: 10},
		nil,
		{Email: "c@x", Down: 5},
	})
	if len(moved) != 2 || len(emails) != 2 || !active["b@x"] || !active["c@x"] || active["a@x"] {
		t.Fatalf("unexpected moved split: moved=%d emails=%v active=%v", len(moved), emails, active)
	}
	emptyMoved, emptyEmails, emptyActive := splitMovedClientTraffics([]*xray.ClientTraffic{{Email: "idle@x"}})
	if emptyMoved == nil || emptyEmails == nil || emptyActive == nil || len(emptyMoved) != 0 || len(emptyEmails) != 0 || len(emptyActive) != 0 {
		t.Fatalf("expected non-nil empty split, got %v/%v/%v", emptyMoved, emptyEmails, emptyActive)
	}
}
