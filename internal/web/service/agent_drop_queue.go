package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

const (
	agentDropNodeQueueCap = 64
	agentDropRPCTimeout   = 10 * time.Second
)

type agentDropNodeWorker struct {
	ch   chan agentClientDropAction
	done chan struct{}
}

var (
	agentDropMu         sync.Mutex
	agentDropWorkers    = make(map[int]*agentDropNodeWorker)
	agentDropStopping   bool
	agentDropActiveWg   sync.WaitGroup
	agentDropBeforeExec func(nodeID int, act agentClientDropAction)
)

func StartAgentDropDispatcher() {
	agentDropMu.Lock()
	agentDropStopping = false
	agentDropMu.Unlock()
}

func StopAgentDropDispatcher() {
	agentDropMu.Lock()
	agentDropStopping = true
	workers := make([]*agentDropNodeWorker, 0, len(agentDropWorkers))
	for nid, w := range agentDropWorkers {
		close(w.ch)
		workers = append(workers, w)
		delete(agentDropWorkers, nid)
	}
	agentDropMu.Unlock()

	for _, w := range workers {
		<-w.done
	}
	agentDropActiveWg.Wait()
}

func WaitAgentDropQueueIdleForTest() {
	StopAgentDropDispatcher()
	StartAgentDropDispatcher()
}

func (s *InboundService) enqueueAgentClientDrops(actions []agentClientDropAction) {
	if len(actions) == 0 {
		return
	}
	hub := agenthub.GetGlobal()
	if hub == nil {
		return
	}

	byNode := make(map[int][]agentClientDropAction)
	for _, act := range actions {
		if act.nodeID > 0 {
			byNode[act.nodeID] = append(byNode[act.nodeID], act)
		}
	}

	for nodeID, nodeActs := range byNode {
		if !hub.IsOnline(nodeID) {
			continue
		}
		w := getOrCreateAgentDropWorker(nodeID)
		if w == nil {
			hub.TriggerSync(nodeID)
			continue
		}
		overflow := false
		for _, act := range nodeActs {
			select {
			case w.ch <- act:
			default:
				overflow = true
			}
		}
		if overflow {
			logger.Warningf("disableInvalidClients: async drop_users queue full for node %d, relying on dirty config sync", nodeID)
			hub.TriggerSync(nodeID)
		}
	}
}

func getOrCreateAgentDropWorker(nodeID int) *agentDropNodeWorker {
	agentDropMu.Lock()
	defer agentDropMu.Unlock()
	if agentDropStopping {
		return nil
	}
	if existing, ok := agentDropWorkers[nodeID]; ok {
		return existing
	}
	w := &agentDropNodeWorker{
		ch:   make(chan agentClientDropAction, agentDropNodeQueueCap),
		done: make(chan struct{}),
	}
	agentDropWorkers[nodeID] = w
	agentDropActiveWg.Add(1)
	go runAgentDropNodeWorker(nodeID, w)
	return w
}

func runAgentDropNodeWorker(nodeID int, w *agentDropNodeWorker) {
	defer close(w.done)
	defer agentDropActiveWg.Done()

	for {
		var (
			act agentClientDropAction
			ok  bool
		)
		select {
		case act, ok = <-w.ch:
			if !ok {
				return
			}
		default:
			agentDropMu.Lock()
			if len(w.ch) == 0 {
				if cur, exists := agentDropWorkers[nodeID]; exists && cur == w {
					delete(agentDropWorkers, nodeID)
				}
				agentDropMu.Unlock()
				return
			}
			agentDropMu.Unlock()
			act, ok = <-w.ch
			if !ok {
				return
			}
		}

		executeSingleAgentDropAction(nodeID, act)
	}
}

func executeSingleAgentDropAction(nodeID int, act agentClientDropAction) {
	if agentDropBeforeExec != nil {
		agentDropBeforeExec(nodeID, act)
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return
	}

	stillDisabledEmails, shouldCallDrop, shouldSync := verifyAgentDropActionState(nodeID, act)
	if shouldCallDrop && len(stillDisabledEmails) > 0 {
		dropSessions := true
		if db := database.GetDB(); db != nil {
			if v, err := (&SettingService{}).GetRestartXrayOnClientDisable(); err == nil {
				dropSessions = v
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDropRPCTimeout)
		callErr := hub.Call(ctx, nodeID, agentproto.MethodDropUsers, agentproto.DropUsersRequest{
			Tag:          act.tag,
			Emails:       stillDisabledEmails,
			DropSessions: dropSessions,
		}, nil)
		cancel()
		if callErr != nil {
			logger.Warningf("disableInvalidClients: async drop_users on agent node %d (%s) failed: %v", nodeID, act.tag, callErr)
		}
	}
	if shouldSync && hub.IsOnline(nodeID) {
		hub.TriggerSync(nodeID)
	}
}

func verifyAgentDropActionState(nodeID int, act agentClientDropAction) (emailsToDrop []string, shouldCallDrop bool, shouldSync bool) {
	db := database.GetDB()
	if db == nil {
		return nil, false, false
	}
	var node model.Node
	if err := db.Select("id", "enable", "config_rev", "config_dirty").Where("id = ?", nodeID).First(&node).Error; err != nil {
		return nil, false, false
	}
	if !node.Enable {
		return nil, false, false
	}
	shouldSync = node.ConfigDirty || (act.configRev > 0 && node.ConfigRev >= act.configRev)
	if !act.inboundEnabled || act.tag == "" || len(act.emails) == 0 {
		return nil, false, shouldSync
	}

	var ib model.Inbound
	if err := db.Select("id", "enable", "settings").Where("node_id = ? AND tag = ?", nodeID, act.tag).First(&ib).Error; err != nil {
		return nil, false, shouldSync
	}
	if !ib.Enable {
		return nil, false, shouldSync
	}

	enabledInSettings := make(map[string]bool)
	if act.configRev > 0 && node.ConfigRev != act.configRev && strings.TrimSpace(ib.Settings) != "" {
		var settings map[string]any
		if json.Unmarshal([]byte(ib.Settings), &settings) == nil {
			if rawClients, ok := settings["clients"].([]any); ok {
				for _, entry := range rawClients {
					cm, ok := entry.(map[string]any)
					if !ok {
						continue
					}
					em, _ := cm["email"].(string)
					en, hasEn := cm["enable"].(bool)
					if em != "" && (!hasEn || en) {
						enabledInSettings[em] = true
					}
				}
			}
		}
	}

	var recs []model.ClientRecord
	if err := db.Select("email", "enable").Where("email IN ?", act.emails).Find(&recs).Error; err != nil {
		return nil, false, shouldSync
	}
	recEnabled := make(map[string]bool, len(recs))
	for _, r := range recs {
		recEnabled[r.Email] = r.Enable
	}

	var traffics []xray.ClientTraffic
	if err := db.Select("email", "enable").Where("email IN ?", act.emails).Find(&traffics).Error; err != nil {
		return nil, false, shouldSync
	}
	ctEnabled := make(map[string]bool, len(traffics))
	ctExists := make(map[string]bool, len(traffics))
	for _, ct := range traffics {
		ctExists[ct.Email] = true
		ctEnabled[ct.Email] = ct.Enable
	}

	filtered := make([]string, 0, len(act.emails))
	for _, em := range act.emails {
		if enabledInSettings[em] {
			continue
		}
		rEn, rHas := recEnabled[em]
		cEn := ctEnabled[em]
		cHas := ctExists[em]
		if rHas && rEn && (!cHas || cEn) {
			continue
		}
		filtered = append(filtered, em)
	}
	if len(filtered) == 0 {
		return nil, false, shouldSync
	}
	return filtered, true, shouldSync
}
