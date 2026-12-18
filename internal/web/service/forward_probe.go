package service

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/tcping"
	"github.com/whjacksonli/xmb/v2/internal/web/websocket"
)

const maxForwardProbeSamples = 20

type ForwardProbeSnapshot struct {
	ForwardID        int                        `json:"forwardId" example:"1"`
	LatencyMs        int                        `json:"latencyMs" example:"38"`
	LossPct          int                        `json:"lossPct" example:"0"`
	ConsecutiveFails int                        `json:"consecutiveFails" example:"0"`
	ProbeSamples     []model.ForwardProbeSample `json:"probeSamples"`
}

var (
	localRelayProbes sync.WaitGroup
	forwardProbeMu   sync.RWMutex
	forwardProbeMap  = make(map[int][]model.ForwardProbeSample)
)

func computeForwardProbeSummary(samples []model.ForwardProbeSample) (latencyMs int, lossPct int, consecutiveFails int) {
	n := len(samples)
	if n == 0 {
		return 0, 0, 0
	}
	failed := 0
	for _, s := range samples {
		if !s.OK {
			failed++
		}
	}
	lossPct = int(math.Round(float64(failed) * 100.0 / float64(n)))
	for i := n - 1; i >= 0; i-- {
		if !samples[i].OK {
			consecutiveFails++
		} else {
			break
		}
	}
	last := samples[n-1]
	if last.OK {
		latencyMs = last.LatencyMs
	}
	return latencyMs, lossPct, consecutiveFails
}

func SnapshotForwardProbes() map[int]ForwardProbeSnapshot {
	forwardProbeMu.RLock()
	defer forwardProbeMu.RUnlock()

	out := make(map[int]ForwardProbeSnapshot, len(forwardProbeMap))
	for fwdID, list := range forwardProbeMap {
		cp := make([]model.ForwardProbeSample, len(list))
		copy(cp, list)
		lat, loss, fails := computeForwardProbeSummary(cp)
		out[fwdID] = ForwardProbeSnapshot{
			ForwardID:        fwdID,
			LatencyMs:        lat,
			LossPct:          loss,
			ConsecutiveFails: fails,
			ProbeSamples:     cp,
		}
	}
	return out
}

func ClearForwardProbeHistory(forwardID int) {
	forwardProbeMu.Lock()
	delete(forwardProbeMap, forwardID)
	forwardProbeMu.Unlock()
}

func ResetAllForwardProbesForTest() {
	localRelayProbes.Wait()
	forwardProbeMu.Lock()
	clear(forwardProbeMap)
	forwardProbeMu.Unlock()
}

func RecordForwardProbes(nodeID int, results []agentproto.ProbeResultItem) []ForwardProbeSnapshot {
	if len(results) == 0 {
		return nil
	}
	allowed := make(map[int]struct{})
	enforceNodeCheck := false
	if nodeID > 0 {
		if db := database.GetDB(); db != nil {
			var ids []int
			if err := db.Model(&model.Forward{}).
				Where("relay_node_id = ?", nodeID).
				Pluck("id", &ids).Error; err == nil {
				enforceNodeCheck = true
				for _, id := range ids {
					allowed[id] = struct{}{}
				}
			}
		}
	}

	nowMs := time.Now().UnixMilli()
	var snapshots []ForwardProbeSnapshot

	forwardProbeMu.Lock()
	for _, r := range results {
		if r.ForwardID <= 0 {
			continue
		}
		if enforceNodeCheck {
			if _, ok := allowed[r.ForwardID]; !ok {
				continue
			}
		}
		sample := model.ForwardProbeSample{
			LatencyMs: max(0, r.LatencyMs),
			OK:        r.OK,
			Timestamp: nowMs,
		}
		if !sample.OK {
			sample.LatencyMs = 0
		}
		cur := append(forwardProbeMap[r.ForwardID], sample)
		if len(cur) > maxForwardProbeSamples {
			cur = append([]model.ForwardProbeSample(nil), cur[len(cur)-maxForwardProbeSamples:]...)
		}
		forwardProbeMap[r.ForwardID] = cur

		cp := make([]model.ForwardProbeSample, len(cur))
		copy(cp, cur)
		lat, loss, fails := computeForwardProbeSummary(cp)
		snapshots = append(snapshots, ForwardProbeSnapshot{
			ForwardID:        r.ForwardID,
			LatencyMs:        lat,
			LossPct:          loss,
			ConsecutiveFails: fails,
			ProbeSamples:     cp,
		})
	}
	forwardProbeMu.Unlock()

	if len(snapshots) > 0 && websocket.HasClients() {
		websocket.BroadcastForwardProbes(snapshots)
		ScheduleAlertsBroadcastCoalesced()
	}
	return snapshots
}

func (s *NodeService) HandleAgentProbe(_ context.Context, nodeID int, results []agentproto.ProbeResultItem) {
	RecordForwardProbes(nodeID, results)
}

func (s *ForwardService) BuildNodeProbeTargets(nodeID int) []agentproto.ProbeTarget {
	if nodeID <= 0 || IsNodeQuotaSuspended(nodeID) {
		return []agentproto.ProbeTarget{}
	}
	db := database.GetDB()
	if db == nil {
		return []agentproto.ProbeTarget{}
	}
	var rows []model.Forward
	if err := db.Where("relay_node_id = ? AND enable = ? AND auto_disabled = ?", nodeID, true, false).
		Order("id asc").
		Find(&rows).Error; err != nil {
		return []agentproto.ProbeTarget{}
	}
	targets := make([]agentproto.ProbeTarget, 0, len(rows))
	for _, f := range rows {
		if f.TargetHost == "" || f.TargetPort < 1 || f.TargetPort > 65535 {
			continue
		}
		targets = append(targets, agentproto.ProbeTarget{
			ForwardID: f.Id,
			Host:      f.TargetHost,
			Port:      f.TargetPort,
		})
	}
	return targets
}

func (s *ForwardService) startLocalRelayProbe() {
	localRelayProbes.Go(func() {
		s.ProbeLocalRelayForwards(context.Background())
	})
}

func (s *ForwardService) ProbeLocalRelayForwards(ctx context.Context) {
	localID := database.LocalNodeID()
	if localID <= 0 {
		return
	}
	targets := s.BuildNodeProbeTargets(localID)
	if len(targets) == 0 {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	results := tcping.ProbeBatch(probeCtx, targets, tcping.DefaultDialTimeout)
	RecordForwardProbes(localID, results)
}
