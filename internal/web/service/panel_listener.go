package service

import (
	"strconv"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/web/entity"
)

type panelListener struct {
	name string
	bind bindAddr
	port int
}

const webListenerName = "web listener"

type settingLookup func(key string) (string, error)

func panelListenersFrom(get settingLookup) ([]panelListener, error) {
	read := func(key string) (string, error) {
		value, err := get(key)
		return effectiveSettingValue(key, value), err
	}
	webListen, err := get("webListen")
	if err != nil {
		return nil, err
	}
	webPort, overridden, overrideErr := config.GetPortOverride()
	if !overridden || overrideErr != nil {
		stored, err := read("webPort")
		if err != nil {
			return nil, err
		}
		if webPort, err = strconv.Atoi(stored); err != nil {
			return nil, common.NewErrorf("panel port %q is not a number", stored)
		}
	}
	return []panelListener{{name: webListenerName, bind: bindAddr{listen: webListen}, port: webPort}}, nil
}

func livePanelListeners() ([]panelListener, error) {
	return panelListenersFrom((&SettingService{}).getString)
}

func (l panelListener) claims(ib *model.Inbound) bool {
	return isLocalInboundNode(ib.NodeID) && ib.Port == l.port &&
		inboundTransports(ib.Protocol, ib.StreamSettings, ib.Settings)&transportTCP != 0 &&
		bindAddrOverlaps(l.bind, inboundBindAddr(ib))
}

func (l panelListener) conflict() *portConflictDetail {
	return &portConflictDetail{PanelListener: l.name, Listen: l.bind.listen, Port: l.port, Transports: transportTCP}
}

func panelListenerClaiming(listeners []panelListener, ib *model.Inbound) *panelListener {
	for i := range listeners {
		if listeners[i].claims(ib) {
			return &listeners[i]
		}
	}
	return nil
}

func checkPanelListenersFree(db *gorm.DB, next []panelListener) error {
	current, err := livePanelListeners()
	if err != nil {
		return err
	}
	ports := make([]int, 0, len(next))
	for _, l := range next {
		ports = append(ports, l.port)
	}
	var rows []*model.Inbound
	if err := whereLocalInbound(db.Model(model.Inbound{}), "node_id").Where("port IN ?", ports).
		Order("id").Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if panelListenerClaiming(current, row) != nil {
			continue
		}
		if l := panelListenerClaiming(next, row); l != nil {
			return common.NewErrorf("the panel's %s cannot use port %d: it is already used by inbound %s on %s",
				l.name, l.port, inboundLabel(row.Remark, row.Tag, row.Id), listenLabel(row.Listen))
		}
	}
	return nil
}

func (s *SettingService) PanelListenerCollisions() ([]string, error) {
	listeners, err := livePanelListeners()
	if err != nil {
		return nil, err
	}
	ports := make([]int, 0, len(listeners))
	for _, l := range listeners {
		ports = append(ports, l.port)
	}
	var rows []*model.Inbound
	if err := whereLocalInbound(database.GetDB().Model(model.Inbound{}), "node_id").
		Where("enable = ? AND port IN ?", true, ports).
		Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	var collisions []string
	for _, row := range rows {
		if l := panelListenerClaiming(listeners, row); l != nil {
			collisions = append(collisions, "inbound "+inboundLabel(row.Remark, row.Tag, row.Id)+" cannot start: "+l.conflict().String())
		}
	}
	return collisions, nil
}

func allSettingListeners(all *entity.AllSetting) ([]panelListener, error) {
	values := map[string]string{
		"webListen": all.WebListen,
		"webPort":   strconv.Itoa(all.WebPort),
	}
	return panelListenersFrom(func(key string) (string, error) { return values[key], nil })
}

func (s *SettingService) checkListenerSetting(key, value string) error {
	next, err := panelListenersFrom(func(k string) (string, error) {
		if k == key {
			return value, nil
		}
		return s.getString(k)
	})
	if err != nil {
		return err
	}
	return checkPanelListenersFree(database.GetDB(), next)
}

func restoreListenerConflict(inbounds []*model.Inbound, settings map[string]string) error {
	listeners, err := panelListenersFrom(func(key string) (string, error) {
		return settings[key], nil
	})
	if err != nil {
		return common.NewErrorf("This file cannot be imported: %v", err)
	}
	for _, ib := range inbounds {
		if !ib.Enable {
			continue
		}
		if l := panelListenerClaiming(listeners, ib); l != nil {
			return common.NewErrorf("Restore refused: inbound %s in this backup cannot start, %s. "+
				"Change the inbound's port or the panel's port, then restore again.",
				inboundLabel(ib.Remark, ib.Tag, ib.Id), l.conflict().String())
		}
	}
	return nil
}

func settingRowsByKey(rows []model.Setting) map[string]string {
	values := make(map[string]string, len(rows))
	for _, row := range rows {
		values[row.Key] = row.Value
	}
	return values
}

func checkSQLiteRestoreListeners(dbPath string) error {
	inbounds, settings, err := database.ReadSQLiteInboundsAndSettings(dbPath)
	if err != nil {
		return common.NewErrorf("This file cannot be imported: %v", err)
	}
	return restoreListenerConflict(inbounds, settingRowsByKey(settings))
}
