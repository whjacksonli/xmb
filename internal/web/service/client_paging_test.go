package service

import (
	"fmt"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func TestClientListPagedSQLMatchesInMemoryAndBoundsQueries(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	db := database.GetDB()
	clientSvc := &ClientService{}
	inboundSvc := &InboundService{}
	settingSvc := &SettingService{}

	localID := database.LocalNodeID()
	agentNode := &model.Node{
		Name:       "JP-Edge",
		Address:    "jp-edge.example.com",
		PublicHost: "jp-edge.example.com",
		Enable:     true,
		Mode:       "agent",
	}
	if err := db.Create(agentNode).Error; err != nil {
		t.Fatal(err)
	}
	agentNID := agentNode.Id

	localIb := &model.Inbound{
		UserId:         1,
		Tag:            "local-vless",
		Remark:         "Local-VLESS",
		Enable:         true,
		Port:           443,
		Protocol:       model.VLESS,
		Up:             1024,
		Down:           2048,
		Settings:       `{"clients":[],"decryption":"none"}`,
		StreamSettings: `{"network":"xhttp","security":"reality"}`,
	}
	agentIb := &model.Inbound{
		UserId:         1,
		NodeID:         &agentNID,
		Tag:            "jp-ss",
		Remark:         "JP-SS",
		Enable:         true,
		Port:           8388,
		Protocol:       model.Shadowsocks,
		Up:             4096,
		Down:           8192,
		Settings:       `{"method":"2022-blake3-aes-128-gcm","clients":[]}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(localIb).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(agentIb).Error; err != nil {
		t.Fatal(err)
	}

	nowMs := time.Now().UnixMilli()
	const totalSeed = 60
	for i := 1; i <= totalSeed; i++ {
		email := fmt.Sprintf("user_%03d@example.com", i)
		enable := i%5 != 0
		totalBytes := int64(10 * 1024 * 1024)
		usedUp := int64(i * 10000)
		expiry := int64(0)
		resetDays := 0
		comment := ""
		if i%7 == 0 {
			usedUp = totalBytes + 500
		}
		if i%11 == 0 {
			expiry = nowMs + 12*3600*1000
		}
		if i%3 == 0 {
			resetDays = 30
			comment = fmt.Sprintf("vip_%d%%special", i)
		}
		rec := &model.ClientRecord{
			Email:      email,
			SubID:      fmt.Sprintf("sub_%03d", i),
			UUID:       fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
			Password:   fmt.Sprintf("pw-%03d", i),
			Auth:       fmt.Sprintf("au-%03d", i),
			Enable:     enable,
			TotalGB:    totalBytes,
			ExpiryTime: expiry,
			Reset:      resetDays,
			Comment:    comment,
		}
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
		if !enable {
			if err := db.Model(&model.ClientRecord{}).Where("id = ?", rec.Id).Update("enable", false).Error; err != nil {
				t.Fatal(err)
			}
		}
		ibTarget := localIb.Id
		if i%2 == 0 {
			ibTarget = agentIb.Id
		}
		if err := db.Create(&model.ClientInbound{ClientId: rec.Id, InboundId: ibTarget}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&xray.ClientTraffic{
			InboundId:  ibTarget,
			Email:      email,
			Enable:     enable,
			Up:         usedUp,
			Down:       100,
			Total:      totalBytes,
			ExpiryTime: expiry,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	inboundSvc.RefreshLocalOnlineClients([]string{"user_001@example.com", "user_002@example.com", "user_005@example.com"}, []string{"local-vless"})
	onlineSet := map[string]struct{}{
		"user_001@example.com": {},
		"user_002@example.com": {},
		"user_005@example.com": {},
	}
	expireDiffMs := int64(3 * 86400000)
	trafficDiffBytes := int64(2 * 1024 * 1024)

	cases := []struct {
		name   string
		params ClientPageParams
	}{
		{"default page 1", ClientPageParams{Page: 1, PageSize: 15}},
		{"default page 2", ClientPageParams{Page: 2, PageSize: 15}},
		{"deactive filter", ClientPageParams{Page: 1, PageSize: 25, Filter: "deactive"}},
		{"disabled alias filter", ClientPageParams{Page: 1, PageSize: 25, Filter: "disabled"}},
		{"unknown filter matches zero", ClientPageParams{Page: 1, PageSize: 25, Filter: "bogus"}},
		{"online filter excludes disabled", ClientPageParams{Page: 1, PageSize: 25, Filter: "online"}},
		{"active filter", ClientPageParams{Page: 1, PageSize: 25, Filter: "active"}},
		{"depleted filter", ClientPageParams{Page: 1, PageSize: 25, Filter: "depleted"}},
		{"expiring filter", ClientPageParams{Page: 1, PageSize: 25, Filter: "expiring"}},
		{"search literal underscore and percent", ClientPageParams{Page: 1, PageSize: 25, Search: "vip_3%"}},
		{"protocol filter shadowsocks", ClientPageParams{Page: 1, PageSize: 25, Protocol: "shadowsocks"}},
		{"inbound filter", ClientPageParams{Page: 1, PageSize: 25, Inbound: fmt.Sprintf("%d", localIb.Id)}},
		{"sort email descend", ClientPageParams{Page: 1, PageSize: 20, Sort: "email", Order: "descend"}},
		{"sort enable ascend", ClientPageParams{Page: 1, PageSize: 20, Sort: "enable", Order: "ascend"}},
		{"command palette omitSummary", ClientPageParams{Page: 1, PageSize: 8, Search: "user_01", OmitSummary: true}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			onlines := inboundSvc.GetOnlineClients()
			sqlRes, err := clientSvc.listPagedSQL(db, tc.params.Page, tc.params.PageSize, tc.params, onlines, onlineSet, nowMs, expireDiffMs, trafficDiffBytes)
			if err != nil {
				t.Fatalf("listPagedSQL: %v", err)
			}
			memRes, err := clientSvc.listPagedInMemory(inboundSvc, tc.params.Page, tc.params.PageSize, tc.params, onlineSet, nowMs, expireDiffMs, trafficDiffBytes)
			if err != nil {
				t.Fatalf("listPagedInMemory: %v", err)
			}
			if sqlRes.Total != memRes.Total || sqlRes.Filtered != memRes.Filtered {
				t.Fatalf("counts mismatch: sql=(%d,%d) mem=(%d,%d)", sqlRes.Total, sqlRes.Filtered, memRes.Total, memRes.Filtered)
			}
			if !reflect.DeepEqual(sqlRes.Summary, memRes.Summary) {
				t.Fatalf("summary mismatch:\nsql=%+v\nmem=%+v", sqlRes.Summary, memRes.Summary)
			}
			if !reflect.DeepEqual(sqlRes.Items, memRes.Items) {
				t.Fatalf("items mismatch:\nsql=%+v\nmem=%+v", sqlRes.Items, memRes.Items)
			}
		})
	}

	t.Run("disabled and deactive return identical 12 disabled rows", func(t *testing.T) {
		resDisabled, err := clientSvc.ListPaged(inboundSvc, settingSvc, ClientPageParams{Page: 1, PageSize: 25, Filter: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		resDeactive, err := clientSvc.ListPaged(inboundSvc, settingSvc, ClientPageParams{Page: 1, PageSize: 25, Filter: "deactive"})
		if err != nil {
			t.Fatal(err)
		}
		if resDisabled.Filtered != 12 || !reflect.DeepEqual(resDisabled.Items, resDeactive.Items) {
			t.Fatalf("expected 12 disabled rows matching deactive, got filtered=%d", resDisabled.Filtered)
		}
	})

	t.Run("command palette omitSummary runs in at most 5 SQL queries", func(t *testing.T) {
		var queryCount atomic.Int64
		const cbName = "test:count_paged_sql"
		if err := db.Callback().Query().Before("gorm:query").Register(cbName, func(*gorm.DB) {
			queryCount.Add(1)
		}); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Callback().Query().Remove(cbName) }()

		res, err := clientSvc.ListPaged(inboundSvc, nil, ClientPageParams{
			Page:        1,
			PageSize:    8,
			Search:      "user_0",
			OmitSummary: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 8 {
			t.Fatalf("expected 8 palette results, got %d", len(res.Items))
		}
		if got := queryCount.Load(); got > 5 {
			t.Fatalf("expected <= 5 SQL queries for CommandPalette search, got %d", got)
		}
	})

	t.Run("inbound options carry topology metadata and node inbound summaries filter by node without full client blobs", func(t *testing.T) {
		opts, err := inboundSvc.GetInboundOptions(1)
		if err != nil {
			t.Fatalf("GetInboundOptions: %v", err)
		}
		if len(opts) != 2 {
			t.Fatalf("expected 2 inbound options, got %d", len(opts))
		}
		if opts[0].Network != "xhttp" || opts[0].Security != "reality" || opts[0].Up != 1024 || opts[0].Down != 2048 {
			t.Fatalf("unexpected first inbound option topology fields: %+v", opts[0])
		}

		if localID > 0 {
			localSummaries, lErr := inboundSvc.GetNodeInboundSummaries(1, localID)
			if lErr != nil {
				t.Fatalf("GetNodeInboundSummaries local: %v", lErr)
			}
			if len(localSummaries) != 1 || localSummaries[0].Id != localIb.Id || localSummaries[0].ClientCount != 30 {
				t.Fatalf("unexpected local node inbound summaries: %+v", localSummaries)
			}
		}

		agentSummaries, aErr := inboundSvc.GetNodeInboundSummaries(1, agentNID)
		if aErr != nil {
			t.Fatalf("GetNodeInboundSummaries agent: %v", aErr)
		}
		if len(agentSummaries) != 1 || agentSummaries[0].Id != agentIb.Id || agentSummaries[0].ClientCount != 30 {
			t.Fatalf("unexpected agent node inbound summaries: %+v", agentSummaries)
		}
	})
}
