package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

const (
	rawTCPStream = `{"network":"tcp"}`
	vlessNoUsers = `{"clients":[],"decryption":"none"}`
)

func configFromInbounds(t *testing.T, rawInbounds ...string) *xray.Config {
	t.Helper()
	var cfg xray.Config
	body := `{"inbounds":[` + strings.Join(rawInbounds, ",") + `]}`
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatalf("unmarshal test config: %v", err)
	}
	return &cfg
}

func seedPanelSettings(t *testing.T, values map[string]string) {
	t.Helper()
	for key, value := range values {
		if err := (&SettingService{}).saveSetting(key, value); err != nil {
			t.Fatalf("seed setting %s: %v", key, err)
		}
	}
}

func TestRestartKeepsTheCoreWhenAnotherProcessHoldsANewInboundsPort(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the fake core is a shell script")
	}
	setupConflictDB(t)
	prevNeedRestart := isNeedXrayRestart.Swap(false)
	t.Cleanup(func() {
		isNeedXrayRestart.Store(prevNeedRestart)
	})
	t.Setenv("XUI_BIN_FOLDER", t.TempDir())
	t.Setenv("XUI_LOG_FOLDER", t.TempDir())
	if err := os.WriteFile(xray.GetBinaryPath(), []byte(fakeXrayCore("26.10.31", true)), 0o755); err != nil {
		t.Fatal(err)
	}
	before := startFakeCore(t)

	held, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	port := held.Addr().(*net.TCPAddr).Port
	seedInboundConflict(t, "busy", "0.0.0.0", port, model.VLESS, rawTCPStream,
		`{"clients":[{"email":"busy@example.com","id":"5f2eb9d6-3a2f-4a55-9812-6ea1e2f7a666","enable":true}],"decryption":"none"}`)

	svc := new(XrayService)
	err = svc.RestartXray(false)
	want := fmt.Sprintf(`xray config refused: inbound "busy" cannot bind *:%d (tcp): another process holds it`, port)
	if err == nil || err.Error() != want {
		t.Fatalf("restart error = %v, want %q", err, want)
	}
	if XrayProcess() != before || !before.IsRunning() {
		t.Fatal("the working core was replaced by a config it cannot bind")
	}

	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := svc.RestartXray(false); err != nil {
		t.Fatalf("restart with the port free: %v", err)
	}
	if after := XrayProcess(); after == before || after == nil || !after.IsRunning() {
		t.Fatal("the core did not take the inbound once its port was free")
	}
}

func TestUnbindableSockets(t *testing.T) {
	tcp, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcp.Close() })
	udp, err := net.ListenPacket("udp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = udp.Close() })
	tcp4, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcp4.Close() })
	shared, err := (&net.ListenConfig{Control: coreListenControl}).Listen(t.Context(), "tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shared.Close() })
	tcpPort := tcp.Addr().(*net.TCPAddr).Port
	udpPort := udp.LocalAddr().(*net.UDPAddr).Port
	tcp4Port := tcp4.Addr().(*net.TCPAddr).Port
	sharedPort := shared.Addr().(*net.TCPAddr).Port

	inbound := func(tag, listen string, port int, protocol, stream string) string {
		return `{"tag":"` + tag + `","listen":"` + listen + `","port":` + strconv.Itoa(port) + `,"protocol":"` + protocol +
			`","settings":{"clients":[]},"streamSettings":` + stream + `}`
	}
	vlessOnTCP := inbound("held-tcp", "0.0.0.0", tcpPort, "vless", rawTCPStream)

	for _, tc := range []struct {
		name            string
		running, wanted string
		want            string
		unixOnly        bool
	}{
		{
			name: "new tcp inbound on held tcp port", wanted: vlessOnTCP,
			want: `inbound "held-tcp" cannot bind *:` + strconv.Itoa(tcpPort) + ` (tcp): another process holds it`,
		},
		{name: "same socket already served by running core", running: vlessOnTCP, wanted: vlessOnTCP},
		{name: "tcp inbound on port held only for udp", wanted: inbound("tcp-beside-udp", "0.0.0.0", udpPort, "vless", rawTCPStream)},
		{
			name: "udp inbound on held udp port", wanted: inbound("held-udp", "0.0.0.0", udpPort, "hysteria", `{}`),
			want: `inbound "held-udp" cannot bind *:` + strconv.Itoa(udpPort) + ` (udp): another process holds it`,
		},
		{name: "IPv6-only inbound beside IPv4 holder", wanted: inbound("v6-only", "::", tcp4Port, "vless", `{"network":"tcp","sockopt":{"v6only":true}}`)},
		{name: "port shared via SO_REUSEPORT", wanted: inbound("shared", "0.0.0.0", sharedPort, "vless", rawTCPStream), unixOnly: true},
		{
			name: "listen address missing on host", wanted: inbound("elsewhere", "192.0.2.1", tcpPort, "vless", rawTCPStream),
			want: `inbound "elsewhere" cannot bind 192.0.2.1:` + strconv.Itoa(tcpPort) + ` (tcp): this host has no such address`, unixOnly: true,
		},
		{name: "missing address excused for tproxy", wanted: inbound("transparent", "192.0.2.1", tcpPort, "dokodemo-door", `{"network":"tcp","sockopt":{"tproxy":"tproxy"}}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unixOnly && goruntime.GOOS == "windows" {
				t.Skip("POSIX socket behavior only")
			}
			var running *xray.Config
			if tc.running != "" {
				running = configFromInbounds(t, tc.running)
			}
			got := ""
			for _, conflict := range unbindableSockets(configFromInbounds(t, tc.wanted), running) {
				got += conflict.String()
			}
			if got != tc.want {
				t.Fatalf("conflicts = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPortConflictWithPanelListeners(t *testing.T) {
	node := 7
	cases := []struct {
		name     string
		settings map[string]string
		xuiPort  string
		inbound  model.Inbound
		want     string
	}{
		{
			name:    "web listener on default port",
			inbound: model.Inbound{Port: 2053, Protocol: model.VLESS, StreamSettings: rawTCPStream, Settings: vlessNoUsers},
			want:    "port 2053 (tcp) already used by this panel's own web listener on *",
		},
		{
			name:    "udp inbound shares port number",
			inbound: model.Inbound{Port: 2053, Protocol: model.Hysteria},
		},
		{
			name:    "node-hosted inbound binds on another host",
			inbound: model.Inbound{Port: 2053, Protocol: model.VLESS, StreamSettings: rawTCPStream, Settings: vlessNoUsers, NodeID: &node},
		},
		{
			name:     "panel and inbound on different addresses",
			settings: map[string]string{"webListen": "127.0.0.2"},
			inbound:  model.Inbound{Listen: "127.0.0.3", Port: 2053, Protocol: model.VLESS, StreamSettings: rawTCPStream, Settings: vlessNoUsers},
		},
		{
			name:     "panel on one address inbound on wildcard",
			settings: map[string]string{"webListen": "127.0.0.2"},
			inbound:  model.Inbound{Listen: "0.0.0.0", Port: 2053, Protocol: model.VLESS, StreamSettings: rawTCPStream, Settings: vlessNoUsers},
			want:     "port 2053 (tcp) already used by this panel's own web listener on 127.0.0.2",
		},
		{
			name:    "XUI_PORT moves web listener off stored port",
			xuiPort: "9000",
			inbound: model.Inbound{Port: 2053, Protocol: model.VLESS, StreamSettings: rawTCPStream, Settings: vlessNoUsers},
		},
		{
			name:    "XUI_PORT is held by web listener",
			xuiPort: "9000",
			inbound: model.Inbound{Port: 9000, Protocol: model.VLESS, StreamSettings: rawTCPStream, Settings: vlessNoUsers},
			want:    "port 9000 (tcp) already used by this panel's own web listener on *",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupConflictDB(t)
			t.Setenv("XUI_PORT", tc.xuiPort)
			seedPanelSettings(t, tc.settings)

			conflict, err := (&InboundService{}).checkPortConflict(&tc.inbound, 0)
			if err != nil {
				t.Fatalf("checkPortConflict: %v", err)
			}
			got := ""
			if conflict != nil {
				got = conflict.String()
			}
			if got != tc.want {
				t.Fatalf("conflict = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPanelListenerCannotMoveOntoAnInbound(t *testing.T) {
	seedTunnel := func(t *testing.T, enable bool) {
		t.Helper()
		row := &model.Inbound{
			Tag: "tunnel-443", Remark: "office tunnel", Enable: true, Listen: "0.0.0.0", Port: 443,
			Protocol: model.Tunnel, Settings: `{"address":"10.0.0.2","port":443,"allowedNetwork":"tcp"}`,
		}
		if err := database.GetDB().Create(row).Error; err != nil {
			t.Fatalf("seed inbound: %v", err)
		}
		if !enable {
			if err := database.GetDB().Model(row).Update("enable", false).Error; err != nil {
				t.Fatalf("disable inbound: %v", err)
			}
		}
	}

	t.Run("panel settings web port", func(t *testing.T) {
		setupConflictDB(t)
		seedTunnel(t, true)
		s := &SettingService{}
		all, err := s.GetAllSetting()
		if err != nil {
			t.Fatalf("GetAllSetting: %v", err)
		}
		all.WebPort = 443
		err = s.UpdateAllSetting(all)
		want := "the panel's web listener cannot use port 443: it is already used by inbound 'office tunnel' (#1) on *"
		if err == nil || err.Error() != want {
			t.Fatalf("UpdateAllSetting error = %v, want %q", err, want)
		}
		if port, _ := s.GetPort(); port != 2053 {
			t.Fatalf("webPort = %d after refused save, want 2053", port)
		}
	})

	t.Run("cli SetPort refused", func(t *testing.T) {
		setupConflictDB(t)
		seedTunnel(t, false)
		s := &SettingService{}
		err := s.SetPort(443)
		want := "the panel's web listener cannot use port 443: it is already used by inbound 'office tunnel' (#1) on *"
		if err == nil || err.Error() != want {
			t.Fatalf("SetPort error = %v, want %q", err, want)
		}
	})

	t.Run("reset reports inbound on default port", func(t *testing.T) {
		setupConflictDB(t)
		seedPanelSettings(t, map[string]string{"webPort": "8443"})
		seedInboundConflict(t, "on-web-port", "", 2053, model.VLESS, rawTCPStream, vlessNoUsers)
		s := &SettingService{}
		if err := s.ResetSettings(); err != nil {
			t.Fatalf("ResetSettings: %v", err)
		}
		after, err := s.PanelListenerCollisions()
		if err != nil {
			t.Fatalf("PanelListenerCollisions: %v", err)
		}
		want := []string{"inbound 'on-web-port' (#1) cannot start: port 2053 (tcp) already used by this panel's own web listener on *"}
		if !slices.Equal(after, want) {
			t.Fatalf("collisions = %q, want %q", after, want)
		}
	})
}

func TestImportDBRefusesInboundOnPanelListener(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("fake core requires POSIX")
	}
	backupDir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", backupDir)
	backupPath := config.GetDBPath()
	if err := database.InitDB(backupPath); err != nil {
		t.Fatalf("InitDB backup: %v", err)
	}
	seedPanelSettings(t, map[string]string{"webPort": "443"})
	tunnel := &model.Inbound{
		UserId: 1, Tag: "tunnel-443", Remark: "office tunnel", Enable: true, Listen: "0.0.0.0", Port: 443,
		Protocol: model.Tunnel, Settings: `{"address":"10.0.0.2","port":443,"allowedNetwork":"tcp"}`,
	}
	if err := database.GetDB().Create(tunnel).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatal(err)
	}

	setupConflictDB(t)
	seedInboundConflict(t, "dest-inbound", "", 62002, model.VLESS, rawTCPStream, vlessNoUsers)
	upload, err := os.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upload.Close() })

	err = (&ServerService{}).ImportDB(upload)
	const want = "Restore refused: inbound 'office tunnel' (#1) in this backup cannot start, " +
		"port 443 (tcp) already used by this panel's own web listener on *. " +
		"Change the inbound's port or the panel's port, then restore again."
	if err == nil || err.Error() != want {
		t.Fatalf("ImportDB error = %v, want %q", err, want)
	}
	var count int64
	if err := database.GetDB().Model(&model.Inbound{}).Where("tag = ?", "dest-inbound").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("dest-inbound count = %d (err=%v), want 1", count, err)
	}
}

func TestPgCopyRowsAndSnapshotAndOversizedCheck(t *testing.T) {
	script := strings.Join([]string{
		`COPY public.inbounds (id, remark, enable, listen, port, protocol, settings, node_id) FROM stdin;`,
		"3\toffice\\ttunnel\tt\t\t443\ttunnel\t{\\n  \"path\": \"C:\\\\\\\\x\"\\n}\t\\N",
		`\.`,
		`COPY "import_host_1".settings (id, key, value) FROM stdin;`,
		"1\twebPort\t443",
		`\.`,
		"",
	}, "\n")
	tables, err := pgCopyRows(strings.NewReader(script))
	if err != nil {
		t.Fatalf("pgCopyRows: %v", err)
	}
	if len(tables["inbounds"]) != 1 || tables["inbounds"][0]["remark"] != "office\ttunnel" {
		t.Fatalf("unexpected parsed rows: %+v", tables)
	}

	cfg := configFromInbounds(t, `{"tag":"in-1","port":10001,"protocol":"vless","settings":{"clients":[]}}`)
	proc := xray.NewProcess(cfg)
	added := configFromInbounds(t, `{"tag":"in-2","port":10002,"protocol":"vless","settings":{"clients":[]}}`).InboundConfigs[0]
	proc.PutInbound(&added)
	if len(proc.GetConfig().InboundConfigs) != 2 {
		t.Fatalf("InboundConfigs len after PutInbound = %d, want 2", len(proc.GetConfig().InboundConfigs))
	}
	proc.DropInbound("in-1")
	if got := proc.GetConfig().InboundConfigs; len(got) != 1 || got[0].Tag != "in-2" {
		t.Fatalf("InboundConfigs after DropInbound = %+v, want only in-2", got)
	}

	var b strings.Builder
	b.WriteString(`{"tag":"huge","port":10003,"protocol":"vless","settings":{"decryption":"none","clients":[`)
	for i := range 50000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":"%08d-0000-4000-8000-000000000000","email":"u-%05d@test"}`, i, i)
	}
	b.WriteString(`]},"streamSettings":{"network":"tcp","security":"none"}}`)
	t.Setenv("XUI_BIN_FOLDER", filepath.Join(t.TempDir(), "bin"))
	if err := xray.CheckAddInbound([]byte(b.String())); !errors.Is(err, xray.ErrAPIRequestTooLarge) {
		t.Fatalf("CheckAddInbound oversized = %v, want ErrAPIRequestTooLarge", err)
	}
}
