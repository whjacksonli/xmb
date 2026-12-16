package service

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

const (
	agentOnlineStaleWindow = 25 * time.Second
	clusterIpStaleSeconds  = int64(30 * 60)
	clusterKickCooldownSec = int64(15)
)

type AgentOnlineSnapshot struct {
	NodeID    int
	NodeKey   string
	UpdatedAt time.Time
	Users     []xray.OnlineUser
}

type clusterObservedIP struct {
	IP        string
	Timestamp int64
	Nodes     map[int]struct{}
}

type storedIPTimestamp struct {
	IP        string `json:"ip"`
	Timestamp int64  `json:"timestamp"`
}

var (
	agentOnlineMu   sync.Mutex
	agentOnlineByID = make(map[int]AgentOnlineSnapshot)

	clusterBanMu   sync.Mutex
	clusterBanSeen = make(map[string]clusterBanRecord)
)

type clusterBanRecord struct {
	lastSeenAt int64
	kickedAt   int64
}

func recordAgentOnlineUsers(nodeID int, nodeKey string, users []xray.OnlineUser) {
	if nodeID <= 0 {
		return
	}
	copied := make([]xray.OnlineUser, 0, len(users))
	now := time.Now().Unix()
	perEmailAttr := make(map[string][]model.ClientIpEntry, len(users))

	for _, u := range users {
		if u.Email == "" {
			continue
		}
		ips := make([]xray.OnlineIP, 0, len(u.IPs))
		entries := make([]model.ClientIpEntry, 0, len(u.IPs))
		for _, ip := range u.IPs {
			cleanIP := strings.TrimSpace(ip.IP)
			if cleanIP == "" {
				continue
			}
			ts := ip.LastSeen
			if ts <= 0 {
				ts = now
			}
			ips = append(ips, xray.OnlineIP{IP: cleanIP, LastSeen: ts})
			entries = append(entries, model.ClientIpEntry{IP: cleanIP, Timestamp: now})
		}
		copied = append(copied, xray.OnlineUser{Email: u.Email, IPs: ips})
		if len(entries) > 0 {
			perEmailAttr[u.Email] = append(perEmailAttr[u.Email], entries...)
		}
	}

	agentOnlineMu.Lock()
	agentOnlineByID[nodeID] = AgentOnlineSnapshot{
		NodeID:    nodeID,
		NodeKey:   nodeKey,
		UpdatedAt: time.Now(),
		Users:     copied,
	}
	agentOnlineMu.Unlock()

	if nodeKey != "" && len(perEmailAttr) > 0 {
		if err := upsertNodeClientIps(nodeKey, perEmailAttr); err != nil {
			logger.Debugf("agenthub: persist node %d client ip attribution failed: %v", nodeID, err)
		}
	}
}

func clearAgentOnlineUsers(nodeID int) {
	agentOnlineMu.Lock()
	delete(agentOnlineByID, nodeID)
	agentOnlineMu.Unlock()
}

func SnapshotAgentOnlineUsers() map[int]AgentOnlineSnapshot {
	hub := agenthub.GetGlobal()
	cutoff := time.Now().Add(-agentOnlineStaleWindow)

	agentOnlineMu.Lock()
	defer agentOnlineMu.Unlock()

	out := make(map[int]AgentOnlineSnapshot, len(agentOnlineByID))
	for id, snap := range agentOnlineByID {
		if snap.UpdatedAt.Before(cutoff) || (hub != nil && !hub.IsOnline(id)) {
			delete(agentOnlineByID, id)
			continue
		}
		out[id] = snap
	}
	return out
}

func EnforceClusterClientIPs(
	localUsers []xray.OnlineUser,
	agentSnaps map[int]AgentOnlineSnapshot,
	localKickFn func(email string, bannedIPs []string),
) ([]string, error) {
	now := time.Now().Unix()
	observedByEmail := make(map[string]map[string]*clusterObservedIP)

	addObservation := func(nodeID int, users []xray.OnlineUser) {
		for _, u := range users {
			email := strings.TrimSpace(u.Email)
			if email == "" || len(u.IPs) == 0 {
				continue
			}
			ipMap := observedByEmail[email]
			if ipMap == nil {
				ipMap = make(map[string]*clusterObservedIP, len(u.IPs))
				observedByEmail[email] = ipMap
			}
			for _, entry := range u.IPs {
				ip := strings.TrimSpace(entry.IP)
				if ip == "" {
					continue
				}
				ts := entry.LastSeen
				if ts <= 0 {
					ts = now
				}
				obs, ok := ipMap[ip]
				if !ok {
					obs = &clusterObservedIP{
						IP:        ip,
						Timestamp: ts,
						Nodes:     make(map[int]struct{}, 2),
					}
					ipMap[ip] = obs
				} else if ts > obs.Timestamp {
					obs.Timestamp = ts
				}
				obs.Nodes[nodeID] = struct{}{}
			}
		}
	}

	addObservation(0, localUsers)
	for nodeID, snap := range agentSnaps {
		addObservation(nodeID, snap.Users)
	}

	if len(observedByEmail) == 0 {
		return nil, nil
	}

	if len(localUsers) > 0 {
		if localGuid, err := (&SettingService{}).GetPanelGuid(); err == nil && localGuid != "" {
			localAttr := make(map[string][]model.ClientIpEntry, len(localUsers))
			for _, u := range localUsers {
				if u.Email == "" {
					continue
				}
				for _, ip := range u.IPs {
					if ip.IP != "" {
						localAttr[u.Email] = append(localAttr[u.Email], model.ClientIpEntry{IP: ip.IP, Timestamp: now})
					}
				}
			}
			if len(localAttr) > 0 {
				_ = upsertNodeClientIps(localGuid, localAttr)
			}
		}
	}

	emails := make([]string, 0, len(observedByEmail))
	for email := range observedByEmail {
		emails = append(emails, email)
	}
	sort.Strings(emails)

	db := database.GetDB()
	type clientLimitRow struct {
		Email   string
		Enable  bool
		LimitIp int
	}
	limitsByEmail := make(map[string]clientLimitRow, len(emails))
	for _, batch := range chunkStrings(emails, sqlInChunk) {
		var rows []clientLimitRow
		if err := db.Model(&model.ClientRecord{}).
			Select("email, enable, limit_ip").
			Where("email IN ?", batch).
			Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			limitsByEmail[r.Email] = r
		}
	}

	existingRows := make(map[string]*model.InboundClientIps, len(emails))
	for _, batch := range chunkStrings(emails, sqlInChunk) {
		var rows []model.InboundClientIps
		if err := db.Where("client_email IN ?", batch).Find(&rows).Error; err != nil {
			return nil, err
		}
		for i := range rows {
			existingRows[rows[i].ClientEmail] = &rows[i]
		}
	}

	type nodeKickPlan struct {
		emails    map[string]struct{}
		bannedIPs map[string]struct{}
	}
	kicksByNode := make(map[int]*nodeKickPlan)
	kickedSet := make(map[string]struct{})
	staleCutoff := now - clusterIpStaleSeconds

	err := db.Transaction(func(tx *gorm.DB) error {
		clusterBanMu.Lock()
		defer clusterBanMu.Unlock()

		for _, email := range emails {
			cfg, knownClient := limitsByEmail[email]
			if !knownClient {
				continue
			}
			liveMap := observedByEmail[email]

			var persisted []storedIPTimestamp
			row := existingRows[email]
			if row != nil && row.Ips != "" {
				_ = json.Unmarshal([]byte(row.Ips), &persisted)
			}

			historical := make([]storedIPTimestamp, 0, len(persisted))
			for _, old := range persisted {
				if old.IP == "" || old.Timestamp < staleCutoff {
					continue
				}
				if _, isLive := liveMap[old.IP]; !isLive {
					historical = append(historical, old)
				}
			}
			sort.Slice(historical, func(i, j int) bool { return historical[i].Timestamp < historical[j].Timestamp })

			liveList := make([]*clusterObservedIP, 0, len(liveMap))
			for _, obs := range liveMap {
				liveList = append(liveList, obs)
			}
			sort.Slice(liveList, func(i, j int) bool {
				if liveList[i].Timestamp != liveList[j].Timestamp {
					return liveList[i].Timestamp < liveList[j].Timestamp
				}
				return liveList[i].IP < liveList[j].IP
			})

			keptLive := liveList
			var evicted []*clusterObservedIP
			if cfg.Enable && cfg.LimitIp > 0 && len(liveList) > cfg.LimitIp {
				splitIdx := len(liveList) - cfg.LimitIp
				evicted = liveList[:splitIdx]
				keptLive = liveList[splitIdx:]
			}

			activeBanKeys := make(map[string]struct{}, len(evicted))
			for _, ev := range evicted {
				key := email + "|" + ev.IP
				activeBanKeys[key] = struct{}{}
				prev, seenBefore := clusterBanSeen[key]
				if seenBefore && ev.Timestamp <= prev.lastSeenAt && now-prev.kickedAt < clusterKickCooldownSec {
					continue
				}
				clusterBanSeen[key] = clusterBanRecord{
					lastSeenAt: ev.Timestamp,
					kickedAt:   now,
				}
				kickedSet[email] = struct{}{}
				for nodeID := range ev.Nodes {
					plan := kicksByNode[nodeID]
					if plan == nil {
						plan = &nodeKickPlan{
							emails:    make(map[string]struct{}),
							bannedIPs: make(map[string]struct{}),
						}
						kicksByNode[nodeID] = plan
					}
					plan.emails[email] = struct{}{}
					plan.bannedIPs[ev.IP] = struct{}{}
				}
			}

			prefix := email + "|"
			for k := range clusterBanSeen {
				if strings.HasPrefix(k, prefix) {
					if _, still := activeBanKeys[k]; !still {
						delete(clusterBanSeen, k)
					}
				}
			}

			outEntries := make([]storedIPTimestamp, 0, len(keptLive)+len(historical))
			for _, k := range keptLive {
				outEntries = append(outEntries, storedIPTimestamp{IP: k.IP, Timestamp: k.Timestamp})
			}
			outEntries = append(outEntries, historical...)
			encoded, mErr := json.Marshal(outEntries)
			if mErr != nil {
				return mErr
			}
			if row == nil {
				if err := tx.Create(&model.InboundClientIps{ClientEmail: email, Ips: string(encoded)}).Error; err != nil {
					return err
				}
			} else {
				row.Ips = string(encoded)
				if err := tx.Save(row).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if localPlan := kicksByNode[0]; localPlan != nil && localKickFn != nil {
		bannedIPs := make([]string, 0, len(localPlan.bannedIPs))
		for ip := range localPlan.bannedIPs {
			bannedIPs = append(bannedIPs, ip)
		}
		sort.Strings(bannedIPs)
		for email := range localPlan.emails {
			localKickFn(email, bannedIPs)
		}
	}

	hub := agenthub.GetGlobal()
	if hub != nil {
		var wg sync.WaitGroup
		for nodeID, plan := range kicksByNode {
			if nodeID <= 0 || !hub.IsOnline(nodeID) {
				continue
			}
			targetEmails := make([]string, 0, len(plan.emails))
			for em := range plan.emails {
				targetEmails = append(targetEmails, em)
			}
			sort.Strings(targetEmails)
			bannedIPs := make([]string, 0, len(plan.bannedIPs))
			for ip := range plan.bannedIPs {
				bannedIPs = append(bannedIPs, ip)
			}
			sort.Strings(bannedIPs)

			wg.Add(1)
			go func(nid int, ems, ips []string) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if callErr := hub.Call(ctx, nid, agentproto.MethodKickUsers, agentproto.KickUsersRequest{
					Emails:    ems,
					BannedIPs: ips,
				}, nil); callErr != nil {
					logger.Warningf("limitIp: kick_users on agent node %d failed: %v", nid, callErr)
				}
			}(nodeID, targetEmails, bannedIPs)
		}
		wg.Wait()
	}

	kicked := make([]string, 0, len(kickedSet))
	for em := range kickedSet {
		kicked = append(kicked, em)
	}
	sort.Strings(kicked)
	return kicked, nil
}
