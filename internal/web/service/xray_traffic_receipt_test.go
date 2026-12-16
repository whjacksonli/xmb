package service

import (
	"fmt"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func TestXrayTrafficBatchReceiptIdempotencyAndOutboundCommit(t *testing.T) {
	db := initTrafficTestDB(t)
	svc := &InboundService{}

	ib := &model.Inbound{Tag: "receipt-in", Protocol: model.VLESS, Enable: true, Settings: `{"clients":[]}`}
	if err := db.Create(ib).Error; err != nil {
		t.Fatal(err)
	}
	seedClientRow(t, "receipt@example", ib.Id, 0, 0, 0)

	tags := []*xray.Traffic{
		{Tag: ib.Tag, IsInbound: true, Up: 19, Down: 23},
		{Tag: "receipt-out", IsOutbound: true, Up: 19, Down: 23},
	}
	clients := []*xray.ClientTraffic{{Email: "receipt@example", Up: 19, Down: 23}}

	if _, _, err := svc.AddXrayTrafficBatch("sample-1", tags, clients); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.AddXrayTrafficBatch("sample-1", tags, clients); err != nil {
		t.Fatal(err)
	}

	var gotIb model.Inbound
	if err := db.First(&gotIb, ib.Id).Error; err != nil {
		t.Fatal(err)
	}
	gotCt := readTraffic(t, db, "receipt@example")
	var gotOb model.OutboundTraffics
	if err := db.Where("tag = ?", "receipt-out").First(&gotOb).Error; err != nil {
		t.Fatal(err)
	}
	if gotIb.Up != 19 || gotIb.Down != 23 || gotCt.Up != 19 || gotCt.Down != 23 || gotOb.Up != 19 || gotOb.Down != 23 {
		t.Fatalf("duplicate sample double-counted: inbound=%d/%d client=%d/%d outbound=%d/%d",
			gotIb.Up, gotIb.Down, gotCt.Up, gotCt.Down, gotOb.Up, gotOb.Down)
	}

	if _, _, err := svc.AddXrayTrafficBatch("sample-2", tags, clients); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&gotIb, ib.Id).Error; err != nil {
		t.Fatal(err)
	}
	gotCt = readTraffic(t, db, "receipt@example")
	if err := db.Where("tag = ?", "receipt-out").First(&gotOb).Error; err != nil {
		t.Fatal(err)
	}
	if gotIb.Up != 38 || gotIb.Down != 46 || gotCt.Up != 38 || gotCt.Down != 46 || gotOb.Up != 38 || gotOb.Down != 46 {
		t.Fatalf("second sample miscounted: inbound=%d/%d client=%d/%d outbound=%d/%d",
			gotIb.Up, gotIb.Down, gotCt.Up, gotCt.Down, gotOb.Up, gotOb.Down)
	}
}

func TestAddTrafficPastTheSQLVariableLimit(t *testing.T) {
	db := initTrafficTestDB(t)
	seedClientRow(t, "alice", 1, 10, 20, 0)
	const n = 33000
	report := make([]*xray.ClientTraffic, 0, n+1)
	for i := range n {
		report = append(report, &xray.ClientTraffic{Email: fmt.Sprintf("idle-%d", i)})
	}
	report = append(report, &xray.ClientTraffic{Email: "alice", Up: 5, Down: 7})
	if _, _, err := (&InboundService{}).AddTraffic(nil, report); err != nil {
		t.Fatalf("AddTraffic with %d reported emails: %v", len(report), err)
	}
	got := readTraffic(t, db, "alice")
	if got.Up != 15 || got.Down != 27 {
		t.Fatalf("alice up/down = %d/%d, want 15/27", got.Up, got.Down)
	}
}

func TestInboundEditSendsNoUpdateForUnchangedClientsAndRepairsNulls(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()
	svc := &InboundService{}

	clients := make([]model.Client, sqlInChunk+2)
	for i := range clients {
		clients[i] = model.Client{
			Email:   fmt.Sprintf("scale-%04d@x", i),
			ID:      fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1),
			Enable:  true,
			TotalGB: 1 << 30,
		}
	}
	ib, _, err := svc.AddInbound(&model.Inbound{
		UserId:         1,
		Tag:            "lifecycle-edit",
		Remark:         "before",
		Port:           43021,
		Enable:         true,
		Protocol:       model.VLESS,
		Settings:       clientsSettings(t, clients),
		StreamSettings: `{"network":"tcp","security":"none"}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	driftedEmail := clients[len(clients)-2].Email
	nullEmail := clients[len(clients)-1].Email
	if err := db.Exec("UPDATE client_traffics SET total = 0 WHERE email = ?", driftedEmail).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE client_traffics SET reset = NULL WHERE email = ?", nullEmail).Error; err != nil {
		t.Fatal(err)
	}

	var updates atomic.Int64
	const cbName = "test:count_lifecycle_updates"
	if err := db.Callback().Update().After("gorm:update").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "client_traffics" {
			updates.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(cbName) })

	form := *ib
	form.Remark = "edited"
	if _, _, err := svc.UpdateInbound(&form); err != nil {
		t.Fatal(err)
	}
	if got := updates.Load(); got != 2 {
		t.Fatalf("save sent %d client_traffics UPDATEs for %d clients, want 2", got, len(clients))
	}
	if got := readTraffic(t, db, driftedEmail); got.Total != 1<<30 {
		t.Fatalf("drifted total = %d, want %d", got.Total, 1<<30)
	}
	var nulls int64
	if err := db.Model(xray.ClientTraffic{}).Where("email = ? AND reset IS NULL", nullEmail).Count(&nulls).Error; err != nil {
		t.Fatal(err)
	}
	if nulls != 0 {
		t.Fatal("NULL reset survived inbound save")
	}
}
