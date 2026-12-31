package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func TestForwardXhttpSplitStreamAndFlowCleanup(t *testing.T) {
	initInboundFlowsTestDB(t)
	db := database.GetDB()

	const (
		upPubKey   = "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE"
		downPubKey = "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI"
	)

	relayNode := &model.Node{
		Name:       "HK-Relay",
		Mode:       "agent",
		Address:    "198.51.100.10",
		PublicHost: "relay-hk.example.com",
		Enable:     true,
		Status:     "online",
	}
	landingNode := &model.Node{
		Name:       "JP-Landing",
		Mode:       "agent",
		Address:    "203.0.113.20",
		PublicHost: "direct-jp.example.com",
		Enable:     true,
		Status:     "online",
	}
	if err := db.Create(relayNode).Error; err != nil {
		t.Fatalf("create relayNode: %v", err)
	}
	if err := db.Create(landingNode).Error; err != nil {
		t.Fatalf("create landingNode: %v", err)
	}

	xhttpLanding := &model.Inbound{
		UserId:   1,
		NodeID:   &landingNode.Id,
		Tag:      "vless-xhttp-jp",
		Remark:   "JP-XHTTP",
		Enable:   true,
		Port:     443,
		Protocol: model.VLESS,
		Settings: `{"clients":[],"decryption":"none","encryption":"none"}`,
		StreamSettings: `{"network":"xhttp","security":"reality","xhttpSettings":{"path":"/xhttp-main","mode":"stream-up","xPaddingBytes":"100-1000"},` +
			`"realitySettings":{"serverNames":["www.amazon.com"],"shortIds":["1a2b"],"settings":{"publicKey":"` + upPubKey + `","fingerprint":"chrome"}}}`,
	}
	if err := db.Create(xhttpLanding).Error; err != nil {
		t.Fatalf("create xhttpLanding: %v", err)
	}

	clientSvc := &ClientService{}
	inboundSvc := &InboundService{}
	fwdSvc := &ForwardService{}
	subSvc := &SubService{}

	if _, err := clientSvc.Create(inboundSvc, &ClientCreatePayload{
		Client: model.Client{
			Email:  "splituser@x",
			ID:     "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
			SubID:  "splitsubtoken001",
			Flow:   "xtls-rprx-vision",
			Enable: true,
		},
		InboundIds: []int{xhttpLanding.Id},
	}); err != nil {
		t.Fatalf("Create client: %v", err)
	}

	t.Run("forward xhttpSubConfig exports extra.downloadSettings with custom uplink and downlink", func(t *testing.T) {
		listenPort := 34567
		enable := true
		createdFwd, err := fwdSvc.Create(context.Background(), ForwardFormInput{
			RelayNodeID:     relayNode.Id,
			ListenPort:      listenPort,
			Network:         "tcp,udp",
			TargetInboundID: &xhttpLanding.Id,
			Enable:          &enable,
			XhttpSubConfig: &model.ForwardXhttpSubConfig{
				Enabled:               true,
				UplinkMode:            "stream-up",
				UplinkPath:            "/up-custom",
				UplinkXPaddingBytes:   "120-900",
				UplinkSNI:             "up.amazon.com",
				DownlinkAddress:       "direct-jp.example.com",
				DownlinkPort:          443,
				DownlinkPath:          "/down-direct",
				DownlinkXPaddingBytes: "100-1000",
				DownlinkSecurity:      "reality",
				DownlinkSNI:           "www.amazon.com",
				DownlinkFingerprint:   "chrome",
				DownlinkPublicKey:     downPubKey,
				DownlinkShortId:       "3c4d",
				DownlinkSpiderX:       "/",
			},
		})
		if err != nil {
			t.Fatalf("ForwardService.Create: %v", err)
		}
		if createdFwd.XhttpSubConfig == nil || !createdFwd.XhttpSubConfig.Enabled {
			t.Fatalf("expected XhttpSubConfig enriched on created forward, got %+v", createdFwd.XhttpSubConfig)
		}

		res, err := subSvc.Resolve("splitsubtoken001", "panel.example.com")
		if err != nil {
			t.Fatalf("SubService.Resolve: %v", err)
		}
		rawBody, err := base64.StdEncoding.DecodeString(res.Body)
		if err != nil {
			t.Fatalf("decode sub: %v", err)
		}
		uriStr := strings.TrimSpace(string(rawBody))
		parsedURL, err := url.Parse(uriStr)
		if err != nil {
			t.Fatalf("parse URI %q: %v", uriStr, err)
		}
		if parsedURL.Host != "relay-hk.example.com:34567" {
			t.Fatalf("URI host = %q, want relay-hk.example.com:34567", parsedURL.Host)
		}
		q := parsedURL.Query()
		if q.Get("type") != "xhttp" || q.Get("mode") != "stream-up" || q.Get("path") != "/up-custom" || q.Get("sni") != "up.amazon.com" {
			t.Fatalf("unexpected uplink query params: %v", q)
		}
		if q.Get("flow") != "" {
			t.Fatalf("xhttp link must not carry flow, got %q", q.Get("flow"))
		}

		var extra map[string]any
		if err := json.Unmarshal([]byte(q.Get("extra")), &extra); err != nil {
			t.Fatalf("unmarshal extra %q: %v", q.Get("extra"), err)
		}
		if extra["xPaddingBytes"] != "120-900" {
			t.Fatalf("extra.xPaddingBytes = %v, want 120-900", extra["xPaddingBytes"])
		}
		dl, _ := extra["downloadSettings"].(map[string]any)
		if dl == nil {
			t.Fatalf("missing extra.downloadSettings in %v", extra)
		}
		if dl["address"] != "direct-jp.example.com" || int(dl["port"].(float64)) != 443 || dl["network"] != "xhttp" || dl["security"] != "reality" {
			t.Fatalf("unexpected downloadSettings top-level: %+v", dl)
		}
		rl, _ := dl["realitySettings"].(map[string]any)
		if rl["publicKey"] != downPubKey || rl["serverName"] != "www.amazon.com" || rl["shortId"] != "3c4d" || rl["fingerprint"] != "chrome" {
			t.Fatalf("unexpected downloadSettings.realitySettings: %+v", rl)
		}
		dlXh, _ := dl["xhttpSettings"].(map[string]any)
		if dlXh["path"] != "/down-direct" || dlXh["xPaddingBytes"] != "100-1000" {
			t.Fatalf("unexpected downloadSettings.xhttpSettings: %+v", dlXh)
		}

		shareLinks, err := fwdSvc.GetShareLinks(createdFwd.Id, "")
		if err != nil || len(shareLinks) != 1 || shareLinks[0].Link != uriStr {
			t.Fatalf("GetShareLinks mismatch: got %+v err=%v, want %q", shareLinks, err, uriStr)
		}

		var beforeNode model.Node
		if err := db.Where("id = ?", relayNode.Id).First(&beforeNode).Error; err != nil {
			t.Fatalf("load relayNode: %v", err)
		}
		if err := db.Model(&model.Node{}).Where("id = ?", relayNode.Id).Update("config_dirty", false).Error; err != nil {
			t.Fatalf("clear dirty: %v", err)
		}
		beforeRev := beforeNode.ConfigRev

		_, err = fwdSvc.Update(context.Background(), createdFwd.Id, ForwardFormInput{
			RelayNodeID:     relayNode.Id,
			ListenPort:      listenPort,
			Network:         "tcp,udp",
			TargetInboundID: &xhttpLanding.Id,
			Enable:          &enable,
			XhttpSubConfig: &model.ForwardXhttpSubConfig{
				Enabled:               true,
				UplinkAddress:         "cdn-edge.example.com",
				UplinkPort:            443,
				UplinkMode:            "packet-up",
				UplinkSecurity:        "tls",
				UplinkSNI:             "cdn-edge.example.com",
				UplinkAlpn:            "h2",
				DownlinkAddress:       "direct-jp.example.com",
				DownlinkPort:          443,
				DownlinkPath:          "/down-direct",
				DownlinkXPaddingBytes: "100-1000",
				DownlinkSecurity:      "reality",
				DownlinkSNI:           "www.amazon.com",
				DownlinkFingerprint:   "chrome",
				DownlinkPublicKey:     downPubKey,
				DownlinkShortId:       "3c4d",
			},
		})
		if err != nil {
			t.Fatalf("ForwardService.Update sub-only change: %v", err)
		}

		var afterNode model.Node
		if err := db.Where("id = ?", relayNode.Id).First(&afterNode).Error; err != nil {
			t.Fatalf("load relayNode after: %v", err)
		}
		if afterNode.ConfigRev != beforeRev || afterNode.ConfigDirty {
			t.Fatalf("subscription-only xhttpSubConfig update must not bump config_rev or mark relay dirty: rev %d->%d dirty=%v", beforeRev, afterNode.ConfigRev, afterNode.ConfigDirty)
		}

		res2, err := subSvc.Resolve("splitsubtoken001", "panel.example.com")
		if err != nil {
			t.Fatalf("SubService.Resolve after CDN TLS uplink override: %v", err)
		}
		rawBody2, _ := base64.StdEncoding.DecodeString(res2.Body)
		u2, err := url.Parse(strings.TrimSpace(string(rawBody2)))
		if err != nil {
			t.Fatalf("parse URI 2: %v", err)
		}
		if u2.Host != "cdn-edge.example.com:443" || u2.Query().Get("security") != "tls" || u2.Query().Get("pbk") != "" {
			t.Fatalf("expected CDN TLS uplink with no reality pbk on outer URI, got %s", u2.String())
		}
	})

	t.Run("inbound downloadSettings normalizes legacy password to publicKey and inherits xPaddingBytes", func(t *testing.T) {
		directIb := &model.Inbound{
			UserId:   1,
			NodeID:   &landingNode.Id,
			Tag:      "vless-xhttp-direct-dl",
			Remark:   "Direct-Split",
			Enable:   true,
			Port:     8443,
			Protocol: model.VLESS,
			Settings: `{"clients":[],"decryption":"none","encryption":"none"}`,
			StreamSettings: `{"network":"xhttp","security":"tls","tlsSettings":{"serverName":"up.example.com","settings":{"fingerprint":"chrome"}},` +
				`"xhttpSettings":{"path":"/up","mode":"packet-up","xPaddingBytes":"150-600","downloadSettings":{"network":"xhttp","address":"203.0.113.20","port":443,"security":"reality","xhttpSettings":{"path":"/dl"},"realitySettings":{"password":"` + downPubKey + `","serverName":"www.cloudflare.com","shortId":"aa11","fingerprint":"chrome"}}}}`,
		}
		if err := db.Create(directIb).Error; err != nil {
			t.Fatalf("create directIb: %v", err)
		}
		if _, err := clientSvc.Create(inboundSvc, &ClientCreatePayload{
			Client: model.Client{
				Email:  "directsplit@x",
				ID:     "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff",
				SubID:  "directsplitsub01",
				Enable: true,
			},
			InboundIds: []int{directIb.Id},
		}); err != nil {
			t.Fatalf("Create directsplit: %v", err)
		}
		res, err := subSvc.Resolve("directsplitsub01", "panel.example.com")
		if err != nil {
			t.Fatalf("Resolve directsplitsub01: %v", err)
		}
		rawBody, _ := base64.StdEncoding.DecodeString(res.Body)
		u, err := url.Parse(strings.TrimSpace(string(rawBody)))
		if err != nil {
			t.Fatalf("parse direct URI: %v", err)
		}
		var extra map[string]any
		if err := json.Unmarshal([]byte(u.Query().Get("extra")), &extra); err != nil {
			t.Fatalf("unmarshal extra: %v", err)
		}
		dl := extra["downloadSettings"].(map[string]any)
		rl := dl["realitySettings"].(map[string]any)
		dlXh := dl["xhttpSettings"].(map[string]any)
		if rl["publicKey"] != downPubKey {
			t.Fatalf("expected realitySettings.publicKey = %q, got %+v", downPubKey, rl)
		}
		if dlXh["xPaddingBytes"] != "150-600" {
			t.Fatalf("expected downloadSettings.xhttpSettings.xPaddingBytes = 150-600, got %+v", dlXh)
		}
	})

	t.Run("switching inbound from TCP+Vision to XHTTP clears client flow on inbound while preserving user default flow", func(t *testing.T) {
		tcpIb := &model.Inbound{
			UserId:         1,
			NodeID:         &landingNode.Id,
			Tag:            "vless-tcp-switch",
			Remark:         "Switch-To-XHTTP",
			Enable:         true,
			Port:           9443,
			Protocol:       model.VLESS,
			Settings:       `{"clients":[],"decryption":"none","encryption":"none"}`,
			StreamSettings: `{"network":"tcp","security":"reality","realitySettings":{"target":"www.cloudflare.com:443","serverNames":["www.cloudflare.com"],"privateKey":"` + upPubKey + `","shortIds":["a1"],"settings":{"publicKey":"` + upPubKey + `","fingerprint":"chrome"}}}`,
		}
		if err := db.Create(tcpIb).Error; err != nil {
			t.Fatalf("create tcpIb: %v", err)
		}
		if _, err := clientSvc.Create(inboundSvc, &ClientCreatePayload{
			Client: model.Client{
				Email:  "switchflow@x",
				ID:     "cccccccc-dddd-4eee-8fff-111111111111",
				SubID:  "switchflowsub001",
				Flow:   "xtls-rprx-vision",
				Enable: true,
			},
			InboundIds: []int{tcpIb.Id},
		}); err != nil {
			t.Fatalf("Create switchflow: %v", err)
		}

		fresh, err := inboundSvc.GetInbound(tcpIb.Id)
		if err != nil {
			t.Fatalf("GetInbound: %v", err)
		}
		editToXhttp := *fresh
		editToXhttp.StreamSettings = `{"network":"xhttp","security":"reality","xhttpSettings":{"path":"/switched","mode":"stream-up"},"realitySettings":{"target":"www.cloudflare.com:443","serverNames":["www.cloudflare.com"],"privateKey":"` + upPubKey + `","shortIds":["a1"],"settings":{"publicKey":"` + upPubKey + `","fingerprint":"chrome"}}}`
		updatedIb, _, err := inboundSvc.UpdateInbound(&editToXhttp)
		if err != nil {
			t.Fatalf("UpdateInbound to xhttp: %v", err)
		}
		if strings.Contains(updatedIb.Settings, "xtls-rprx-vision") {
			t.Fatalf("expected residual xtls-rprx-vision stripped from settings after switching to XHTTP, got %s", updatedIb.Settings)
		}
		ibClients, err := clientSvc.ListForInbound(nil, tcpIb.Id)
		if err != nil || len(ibClients) != 1 || ibClients[0].Flow != "" {
			t.Fatalf("expected empty flow_override on switched XHTTP inbound, got %+v err=%v", ibClients, err)
		}
		rec, err := clientSvc.GetRecordByEmail(nil, "switchflow@x")
		if err != nil {
			t.Fatalf("GetRecordByEmail: %v", err)
		}
		intended, err := clientSvc.IntendedFlow(nil, rec)
		if err != nil || intended != "xtls-rprx-vision" {
			t.Fatalf("expected IntendedFlow preserved as xtls-rprx-vision, got %q err=%v", intended, err)
		}
	})
}
