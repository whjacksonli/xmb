package job

import (
	"encoding/json"
	"sync"

	"github.com/google/uuid"

	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/service"
	"github.com/whjacksonli/xmb/v2/internal/web/service/outbound"
	"github.com/whjacksonli/xmb/v2/internal/web/websocket"
	"github.com/whjacksonli/xmb/v2/internal/xray"

	"github.com/valyala/fasthttp"
)

type XrayTrafficJob struct {
	settingService  service.SettingService
	xrayService     service.XrayService
	inboundService  service.InboundService
	nodeService     service.NodeService
	outboundService outbound.OutboundService
	runMu           sync.Mutex
	pending         *xrayTrafficSample
}

type xrayTrafficSample struct {
	id       string
	traffics []*xray.Traffic
	clients  []*xray.ClientTraffic
}

const clientStatsSnapshotMaxClients = 5000

func splitMovedClientTraffics(clientTraffics []*xray.ClientTraffic) ([]*xray.ClientTraffic, []string, map[string]bool) {
	capacity := 0
	for _, ct := range clientTraffics {
		if ct != nil && ct.Up+ct.Down > 0 {
			capacity++
		}
	}
	moved := make([]*xray.ClientTraffic, 0, capacity)
	emails := make([]string, 0, capacity)
	active := make(map[string]bool, capacity)
	for _, ct := range clientTraffics {
		if ct == nil || ct.Up+ct.Down <= 0 {
			continue
		}
		moved = append(moved, ct)
		emails = append(emails, ct.Email)
		active[ct.Email] = true
	}
	return moved, emails, active
}

func NewXrayTrafficJob() *XrayTrafficJob {
	return new(XrayTrafficJob)
}

func (j *XrayTrafficJob) pollTraffic(collect func() ([]*xray.Traffic, []*xray.ClientTraffic, error)) (sample *xrayTrafficSample, needRestart, clientsDisabled bool) {
	if j.pending == nil {
		traffics, clients, err := collect()
		if err != nil {
			return nil, false, false
		}
		j.pending = &xrayTrafficSample{id: uuid.NewString(), traffics: traffics, clients: clients}
	}
	sample = j.pending
	needRestart, clientsDisabled, err := j.inboundService.AddXrayTrafficBatch(sample.id, sample.traffics, sample.clients)
	if err != nil {
		logger.Warning("Xray traffic commit not confirmed, retaining sample for retry:", err)
		return nil, false, false
	}
	j.pending = nil
	return sample, needRestart, clientsDisabled
}

func (j *XrayTrafficJob) Run() {
	j.runMu.Lock()
	defer j.runMu.Unlock()

	localRunning := j.xrayService.IsXrayRunning()
	var sample *xrayTrafficSample
	var needRestart, clientsDisabled bool
	if j.pending != nil || localRunning {
		sample, needRestart, clientsDisabled = j.pollTraffic(j.xrayService.GetXrayTraffic)
	}
	if sample == nil {
		lcRestart, lcDisabled, lcErr := j.inboundService.MaintainTrafficLifecycle()
		if lcErr != nil {
			logger.Warning("periodic traffic lifecycle maintenance failed:", lcErr)
		} else {
			if lcDisabled {
				websocket.BroadcastInvalidate(websocket.MessageTypeInbounds)
				websocket.BroadcastInvalidate(websocket.MessageTypeClients)
			}
			if lcRestart {
				j.xrayService.SetToNeedRestart()
			}
		}
	}
	nodeTraffics, agentClientDeltas, hasOnlineAgents := j.nodeService.MergedAgentLiveTraffic()
	if sample == nil && !hasOnlineAgents {
		return
	}

	var traffics []*xray.Traffic
	var clientTraffics []*xray.ClientTraffic
	if sample != nil {
		traffics, clientTraffics = sample.traffics, sample.clients
		service.RecordLocalLiveTraffic(traffics)
		if clientsDisabled {
			restartOnDisable, settingErr := j.settingService.GetRestartXrayOnClientDisable()
			if settingErr != nil {
				logger.Warning("get RestartXrayOnClientDisable failed:", settingErr)
			}
			if restartOnDisable {
				if !j.xrayService.IsXrayRunning() {
					j.xrayService.QueueSessionDropRestart()
					needRestart = true
				} else if err := j.xrayService.RestartXrayDroppingSessions(); err != nil {
					logger.Warning("reconcile xray after disabling clients failed:", err)
					j.xrayService.QueueSessionDropRestart()
					needRestart = true
				}
			}
			websocket.BroadcastInvalidate(websocket.MessageTypeInbounds)
		}
		if needRestart {
			j.xrayService.SetToNeedRestart()
		}
		if ExternalTrafficInformEnable, err := j.settingService.GetExternalTrafficInformEnable(); ExternalTrafficInformEnable {
			j.informTrafficToExternalAPI(traffics, clientTraffics)
		} else if err != nil {
			logger.Warning("get ExternalTrafficInformEnable failed:", err)
		}
	}

	var movedTraffics []*xray.ClientTraffic
	var activeEmails []string
	if j.xrayService.IsXrayRunning() && sample != nil {
		var deltaActive map[string]bool
		movedTraffics, activeEmails, deltaActive = splitMovedClientTraffics(clientTraffics)
		if onlineUsers, apiMode, ouErr := j.xrayService.GetOnlineUsers(); ouErr != nil {
			logger.Debug("get online users from xray api failed:", ouErr)
		} else if apiMode {
			idleOnline := make([]string, 0, len(onlineUsers))
			for _, u := range onlineUsers {
				if !deltaActive[u.Email] {
					activeEmails = append(activeEmails, u.Email)
					idleOnline = append(idleOnline, u.Email)
				}
			}
			if err := j.inboundService.BumpClientsLastOnline(idleOnline); err != nil {
				logger.Warning("bump last online for connected clients failed:", err)
			}
		}
		activeInboundTags := make([]string, 0, len(traffics))
		for _, tr := range traffics {
			if tr != nil && tr.IsInbound && tr.Up+tr.Down > 0 {
				activeInboundTags = append(activeInboundTags, tr.Tag)
			}
		}
		j.inboundService.RefreshLocalOnlineClients(activeEmails, activeInboundTags)
	}

	if len(agentClientDeltas) > 0 {
		mergedByEmail := make(map[string]*xray.ClientTraffic, len(movedTraffics)+len(agentClientDeltas))
		order := make([]string, 0, len(movedTraffics)+len(agentClientDeltas))
		for _, ct := range movedTraffics {
			if ct == nil || ct.Email == "" {
				continue
			}
			cp := *ct
			mergedByEmail[ct.Email] = &cp
			order = append(order, ct.Email)
		}
		for _, ct := range agentClientDeltas {
			if ct == nil || ct.Email == "" {
				continue
			}
			if existing, ok := mergedByEmail[ct.Email]; ok {
				existing.Up += ct.Up
				existing.Down += ct.Down
			} else {
				cp := *ct
				mergedByEmail[ct.Email] = &cp
				order = append(order, ct.Email)
				activeEmails = append(activeEmails, ct.Email)
			}
		}
		movedTraffics = make([]*xray.ClientTraffic, 0, len(order))
		for _, em := range order {
			movedTraffics = append(movedTraffics, mergedByEmail[em])
		}
	}

	if !websocket.HasClients() {
		return
	}

	snapshot := true
	if total, countErr := j.inboundService.CountClientTraffics(); countErr != nil {
		logger.Warning("count client traffics for websocket failed:", countErr)
	} else if total > clientStatsSnapshotMaxClients {
		snapshot = false
	}

	var stats []*xray.ClientTraffic
	var statsErr error
	if snapshot {
		stats, statsErr = j.inboundService.GetAllClientTraffics()
	} else {
		stats, statsErr = j.inboundService.GetActiveClientTraffics(activeEmails)
	}
	if statsErr != nil {
		logger.Warning("get client traffics for websocket failed:", statsErr)
	}

	lastOnlineMap := make(map[string]int64, len(stats))
	for _, ct := range stats {
		if ct != nil {
			lastOnlineMap[ct.Email] = ct.LastOnline
		}
	}
	onlineClients := j.inboundService.GetOnlineClients()
	if onlineClients == nil {
		onlineClients = []string{}
	}
	trafficPayload := map[string]any{
		"clientTraffics": movedTraffics,
		"onlineClients":  onlineClients,
		"onlineByGuid":   j.inboundService.GetOnlineClientsByGuid(),
		"activeInbounds": j.inboundService.GetActiveInboundsByGuid(),
		"lastOnlineMap":  lastOnlineMap,
	}
	if sample != nil {
		trafficPayload["traffics"] = traffics
	}
	if hasOnlineAgents {
		trafficPayload["nodeTraffics"] = nodeTraffics
	}
	websocket.BroadcastTraffic(trafficPayload)

	clientStatsPayload := map[string]any{"snapshot": snapshot}
	if len(stats) > 0 {
		clientStatsPayload["clients"] = stats
	}
	if inboundSummary, err := j.inboundService.GetInboundsTrafficSummary(); err != nil {
		logger.Warning("get inbounds traffic summary for websocket failed:", err)
	} else if len(inboundSummary) > 0 {
		clientStatsPayload["inbounds"] = inboundSummary
	}
	if len(clientStatsPayload) > 1 {
		websocket.BroadcastClientStats(clientStatsPayload)
	}

	if sample != nil {
		if updatedOutbounds, err := j.outboundService.GetOutboundsTraffic(); err == nil && updatedOutbounds != nil {
			websocket.BroadcastOutbounds(updatedOutbounds)
		} else if err != nil {
			logger.Warning("get all outbounds for websocket failed:", err)
		}
		for _, tr := range traffics {
			if tr != nil && tr.IsInbound && len(tr.Tag) > 4 && tr.Tag[:4] == "fwd-" && (tr.Up > 0 || tr.Down > 0) {
				service.ScheduleForwardsBroadcastCoalesced()
				break
			}
		}
	}
}

func (j *XrayTrafficJob) informTrafficToExternalAPI(inboundTraffics []*xray.Traffic, clientTraffics []*xray.ClientTraffic) {
	informURL, err := j.settingService.GetExternalTrafficInformURI()
	if err != nil {
		logger.Warning("get ExternalTrafficInformURI failed:", err)
		return
	}
	informURL, err = service.SanitizePublicHTTPURL(informURL, false)
	if err != nil {
		logger.Warning("ExternalTrafficInformURI blocked:", err)
		return
	}
	requestBody, err := json.Marshal(map[string]any{"clientTraffics": clientTraffics, "inboundTraffics": inboundTraffics})
	if err != nil {
		logger.Warning("parse client/inbound traffic failed:", err)
		return
	}
	request := fasthttp.AcquireRequest()
	defer fasthttp.ReleaseRequest(request)
	request.Header.SetMethod("POST")
	request.Header.SetContentType("application/json; charset=UTF-8")
	request.SetBody(requestBody)
	request.SetRequestURI(informURL)
	response := fasthttp.AcquireResponse()
	defer fasthttp.ReleaseResponse(response)
	if err := fasthttp.Do(request, response); err != nil {
		logger.Warning("POST ExternalTrafficInformURI failed:", err)
	}
}
