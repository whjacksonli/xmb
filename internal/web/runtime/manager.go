package runtime

import (
	"errors"
	"sync"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

type Manager struct {
	local Runtime

	mu              sync.RWMutex
	agents          map[int]*AgentRuntime
	overrides       map[int]Runtime
	localOverride   Runtime
	agentDispatcher AgentDispatcher
}

func NewManager(localDeps LocalDeps) *Manager {
	return &Manager{
		local:  NewLocal(localDeps),
		agents: make(map[int]*AgentRuntime),
	}
}

func (m *Manager) SetAgentDispatcher(d AgentDispatcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.agentDispatcher = d
	clear(m.agents)
}

func (m *Manager) SetRuntimeOverride(nodeID int, rt Runtime) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rt == nil {
		delete(m.overrides, nodeID)
		return
	}
	if m.overrides == nil {
		m.overrides = make(map[int]Runtime)
	}
	m.overrides[nodeID] = rt
}

func (m *Manager) SetLocalRuntimeOverride(rt Runtime) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.localOverride = rt
}

func (m *Manager) localRuntime() Runtime {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.localOverride != nil {
		return m.localOverride
	}
	return m.local
}

func (m *Manager) RuntimeFor(nodeID *int) (Runtime, error) {
	if nodeID == nil {
		return m.localRuntime(), nil
	}
	m.mu.RLock()
	if rt, ok := m.overrides[*nodeID]; ok {
		m.mu.RUnlock()
		return rt, nil
	}
	if rt, ok := m.agents[*nodeID]; ok {
		m.mu.RUnlock()
		return rt, nil
	}
	m.mu.RUnlock()

	n, err := loadNode(*nodeID)
	if err != nil {
		return nil, err
	}
	if n.Mode == "local" {
		return m.localRuntime(), nil
	}
	if n.IsExternal() {
		return nil, errors.New("external front node " + n.Name + " has no managed runtime")
	}
	if !n.Enable {
		return nil, errors.New("node " + n.Name + " is disabled")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if rt, ok := m.agents[*nodeID]; ok {
		return rt, nil
	}
	rt := NewAgentRuntime(n, m.agentDispatcher)
	m.agents[*nodeID] = rt
	return rt, nil
}

func (m *Manager) Local() Runtime { return m.local }

func (m *Manager) InvalidateNode(nodeID int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.agents, nodeID)
}

func loadNode(id int) (*model.Node, error) {
	db := database.GetDB()
	n := &model.Node{}
	if err := db.Model(model.Node{}).Where("id = ?", id).First(n).Error; err != nil {
		return nil, err
	}
	return n, nil
}

var (
	managerMu sync.RWMutex
	manager   *Manager
)

func SetManager(m *Manager) {
	managerMu.Lock()
	defer managerMu.Unlock()
	manager = m
}

func GetManager() *Manager {
	managerMu.RLock()
	defer managerMu.RUnlock()
	return manager
}
