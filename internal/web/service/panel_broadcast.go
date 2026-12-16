package service

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/web/websocket"
)

type panelBroadcastFlags uint32

const (
	panelBroadcastNodes panelBroadcastFlags = 1 << iota
	panelBroadcastForwards
	panelBroadcastAlerts
)

var (
	panelBroadcastCoalesceWindow = time.Second

	panelBroadcastMu      sync.Mutex
	panelBroadcastPending panelBroadcastFlags
	panelBroadcastTimer   *time.Timer
	panelBroadcastRunning sync.WaitGroup

	panelBroadcastHasClientsOverride func() bool
	panelBroadcastPassCount          atomic.Int64
	panelBroadcastNodesQueryCount    atomic.Int64
	panelBroadcastForwardsQueryCount atomic.Int64
)

func panelBroadcastHasListeners() bool {
	if panelBroadcastHasClientsOverride != nil {
		return panelBroadcastHasClientsOverride()
	}
	return websocket.HasClients()
}

func ScheduleNodesBroadcastCoalesced() {
	schedulePanelBroadcastCoalesced(panelBroadcastNodes | panelBroadcastAlerts)
}

func ScheduleForwardsBroadcastCoalesced() {
	schedulePanelBroadcastCoalesced(panelBroadcastForwards | panelBroadcastAlerts)
}

func ScheduleAlertsBroadcastCoalesced() {
	schedulePanelBroadcastCoalesced(panelBroadcastAlerts)
}

func schedulePanelBroadcastCoalesced(flags panelBroadcastFlags) {
	if flags == 0 || !panelBroadcastHasListeners() {
		return
	}
	panelBroadcastMu.Lock()
	panelBroadcastPending |= flags
	if panelBroadcastTimer == nil {
		win := panelBroadcastCoalesceWindow
		panelBroadcastRunning.Add(1)
		panelBroadcastTimer = time.AfterFunc(win, func() {
			defer panelBroadcastRunning.Done()
			flushPendingPanelBroadcast()
		})
	}
	panelBroadcastMu.Unlock()
}

func FlushPanelBroadcastNow(flags panelBroadcastFlags) {
	if !panelBroadcastHasListeners() {
		cancelPendingPanelBroadcast()
		return
	}
	merged := takePendingPanelBroadcast(flags)
	if merged == 0 {
		return
	}
	executePanelBroadcastPass(merged)
}

func FlushPanelBroadcastNowAsync(flags panelBroadcastFlags) {
	if !panelBroadcastHasListeners() {
		cancelPendingPanelBroadcast()
		return
	}
	merged := takePendingPanelBroadcast(flags)
	if merged == 0 {
		return
	}
	panelBroadcastRunning.Add(1)
	go func() {
		defer panelBroadcastRunning.Done()
		executePanelBroadcastPass(merged)
	}()
}

func BroadcastNodesAndForwardsIfConnected() {
	FlushPanelBroadcastNow(panelBroadcastNodes | panelBroadcastForwards | panelBroadcastAlerts)
}

func flushPendingPanelBroadcast() {
	panelBroadcastMu.Lock()
	flags := panelBroadcastPending
	panelBroadcastPending = 0
	panelBroadcastTimer = nil
	panelBroadcastMu.Unlock()

	if flags == 0 || !panelBroadcastHasListeners() {
		return
	}
	executePanelBroadcastPass(flags)
}

func takePendingPanelBroadcast(extra panelBroadcastFlags) panelBroadcastFlags {
	panelBroadcastMu.Lock()
	defer panelBroadcastMu.Unlock()
	merged := panelBroadcastPending | extra
	panelBroadcastPending = 0
	if panelBroadcastTimer != nil {
		if panelBroadcastTimer.Stop() {
			panelBroadcastRunning.Done()
		}
		panelBroadcastTimer = nil
	}
	return merged
}

func cancelPendingPanelBroadcast() {
	panelBroadcastMu.Lock()
	defer panelBroadcastMu.Unlock()
	panelBroadcastPending = 0
	if panelBroadcastTimer != nil {
		if panelBroadcastTimer.Stop() {
			panelBroadcastRunning.Done()
		}
		panelBroadcastTimer = nil
	}
}

func executePanelBroadcastPass(flags panelBroadcastFlags) {
	if flags == 0 || !panelBroadcastHasListeners() {
		return
	}
	panelBroadcastPassCount.Add(1)

	var (
		nodes    []*model.Node
		forwards []*model.Forward
		err      error
	)
	needNodes := (flags & (panelBroadcastNodes | panelBroadcastAlerts)) != 0
	needForwards := (flags & (panelBroadcastForwards | panelBroadcastAlerts)) != 0

	if needNodes {
		panelBroadcastNodesQueryCount.Add(1)
		nodes, err = (&NodeService{}).GetAll()
		if err != nil {
			nodes = nil
		}
	}
	if needForwards {
		panelBroadcastForwardsQueryCount.Add(1)
		forwards, err = (&ForwardService{}).List(ForwardListFilter{})
		if err != nil {
			forwards = nil
		}
	}

	if (flags&panelBroadcastNodes) != 0 && nodes != nil {
		websocket.BroadcastNodes(nodes)
	}
	if (flags&panelBroadcastForwards) != 0 && forwards != nil {
		websocket.BroadcastForwards(forwards)
	}
	if (flags&panelBroadcastAlerts) != 0 && nodes != nil && forwards != nil {
		if alerts, aErr := (&AlertService{}).ListWithSnapshots(time.Now(), nodes, forwards); aErr == nil {
			websocket.BroadcastAlerts(alerts)
		}
	}
}

func WaitPanelBroadcastIdleForTest() {
	panelBroadcastRunning.Wait()
}
