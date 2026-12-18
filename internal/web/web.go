package web

import (
	"context"
	"crypto/tls"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/util/netpolicy"
	"github.com/whjacksonli/xmb/v2/internal/util/sys"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
	"github.com/whjacksonli/xmb/v2/internal/web/controller"
	"github.com/whjacksonli/xmb/v2/internal/web/job"
	"github.com/whjacksonli/xmb/v2/internal/web/locale"
	"github.com/whjacksonli/xmb/v2/internal/web/middleware"
	"github.com/whjacksonli/xmb/v2/internal/web/network"
	"github.com/whjacksonli/xmb/v2/internal/web/runtime"
	"github.com/whjacksonli/xmb/v2/internal/web/service"
	"github.com/whjacksonli/xmb/v2/internal/web/service/panel"
	"github.com/whjacksonli/xmb/v2/internal/web/websocket"

	"github.com/gin-contrib/gzip"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"
)

//go:embed translation/*
var i18nFS embed.FS

// distFS embeds the Vite-built frontend (internal/web/dist/). Every user-facing
// HTML route is served straight out of this FS — the legacy Go
// templates and `web/assets/` tree are gone post-Phase 8.

//go:embed all:dist
var distFS embed.FS

var startTime = time.Now()

var xrayTrafficJob = job.NewXrayTrafficJob()

// cronPanicLogger adapts the package logger to cron's Printf-style logger so a
// panicking scheduled job is recovered and logged instead of crashing the panel.
type cronPanicLogger struct{}

func (cronPanicLogger) Printf(format string, args ...any) { logger.Errorf(format, args...) }

// wrapDistFS adapts the embedded `dist/` directory so it can be mounted
// as the panel's `/assets/` static route. Vite emits its bundled JS/CSS
// under `dist/assets/`; serving the FS rooted at `dist/assets` makes
// `/assets/<hash>.js` URLs resolve directly.
type wrapDistFS struct {
	dist embed.FS
}

func (f *wrapDistFS) Open(name string) (fs.File, error) {
	file, err := f.dist.Open("dist/assets/" + name)
	if err != nil {
		return nil, err
	}
	return &wrapAssetsFile{
		File: file,
	}, nil
}

type wrapAssetsFile struct {
	fs.File
}

func (f *wrapAssetsFile) Stat() (fs.FileInfo, error) {
	info, err := f.File.Stat()
	if err != nil {
		return nil, err
	}
	return &wrapAssetsFileInfo{
		FileInfo: info,
	}, nil
}

type wrapAssetsFileInfo struct {
	fs.FileInfo
}

func (f *wrapAssetsFileInfo) ModTime() time.Time {
	return startTime
}

// EmbeddedDist returns the embedded Vite-built frontend filesystem.
// Controllers serve their HTML out of this FS via the dist-page handler
// installed in NewEngine().
func EmbeddedDist() embed.FS {
	return distFS
}

type Server struct {
	httpServer *http.Server
	listener   net.Listener

	index   *controller.IndexController
	panel   *controller.PanelController
	api     *controller.APIController
	ws      *controller.WebSocketController
	agentWS *controller.AgentWSController
	sub     *controller.SubController

	xrayService    service.XrayService
	settingService service.SettingService
	nodeService    service.NodeService
	forwardService service.ForwardService
	wsHub          *websocket.Hub
	agentHub       *agenthub.Hub

	cron *cron.Cron

	ctx    context.Context
	cancel context.CancelFunc
}

// NewServer creates a new web server instance with a cancellable context.
func NewServer() *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		ctx:    ctx,
		cancel: cancel,
	}
}

func (s *Server) isDirectHTTPSConfigured() bool {
	certFile, certErr := s.settingService.GetCertFile()
	keyFile, keyErr := s.settingService.GetKeyFile()
	if certErr != nil || keyErr != nil || certFile == "" || keyFile == "" {
		return false
	}
	_, err := tls.LoadX509KeyPair(certFile, keyFile)
	return err == nil
}

// initRouter initializes Gin, registers middleware, templates, static
// assets, controllers and returns the configured engine.
func (s *Server) initRouter() (*gin.Engine, error) {
	if config.IsDebug() {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.DefaultWriter = io.Discard
		gin.DefaultErrorWriter = io.Discard
		gin.SetMode(gin.ReleaseMode)
	}

	engine := gin.New()
	engine.Use(gin.Logger(), middleware.RecoveryMiddleware())
	directHTTPS := s.isDirectHTTPSConfigured()
	sendHSTS := directHTTPS && !config.IsSkipHSTS()
	engine.Use(middleware.SecurityHeadersMiddleware(sendHSTS))

	// Cap request bodies on state-changing requests so a stolen session/API
	// token or a buggy client can't force large allocations or long DB
	// transactions via bulk create/attach/import endpoints. GET/HEAD/OPTIONS
	// carry no body and are left untouched. Database restore legitimately accepts
	// large backups and streams them to disk, so only its exact route suffix is
	// exempt. Follow-up: make the limit a setting.
	const maxRequestBodyBytes = 10 << 20 // 10 MiB
	engine.Use(middleware.MaxBodyBytes(maxRequestBodyBytes, "/panel/api/server/importDB"))

	webDomain, err := s.settingService.GetWebDomain()
	if err != nil {
		return nil, err
	}

	secret, err := s.settingService.GetSecret()
	if err != nil {
		return nil, err
	}

	basePath, err := s.settingService.GetBasePath()
	if err != nil {
		return nil, err
	}
	agentPath, apErr := s.settingService.GetAgentPath()
	if apErr != nil || agentPath == "" {
		agentPath = "xmb-agent"
	}

	if webDomain != "" {
		agentWSPaths := []string{basePath + agentPath + "/ws"}
		if basePath != "/" {
			agentWSPaths = append(agentWSPaths, "/"+agentPath+"/ws")
		}
		engine.Use(middleware.DomainValidatorWithAgentAllow(webDomain, agentWSPaths, func() []string {
			var hosts []string
			if directHost, dErr := s.settingService.GetAgentDirectHost(); dErr == nil && directHost != "" {
				hosts = append(hosts, directHost)
			}
			if publicBase, pErr := s.settingService.GetPublicBaseURL(); pErr == nil && publicBase != "" {
				if parsed, uErr := url.Parse(publicBase); uErr == nil && parsed.Hostname() != "" {
					hosts = append(hosts, parsed.Hostname())
				}
			}
			return hosts
		}))
	}
	assetsBasePath := basePath + "assets/"
	engine.Use(gzip.Gzip(gzip.DefaultCompression, gzip.WithExcludedPaths([]string{assetsBasePath})))

	store := cookie.NewStore(secret)
	// Configure default session cookie options, including expiration (MaxAge)
	sessionOptions := sessions.Options{
		Path:     basePath,
		HttpOnly: true,
		Secure:   directHTTPS,
		SameSite: http.SameSiteLaxMode,
	}
	if sessionMaxAge, err := s.settingService.GetSessionMaxAge(); err == nil && sessionMaxAge > 0 {
		sessionOptions.MaxAge = sessionMaxAge * 60 // minutes -> seconds
	}
	store.Options(sessionOptions)
	engine.Use(sessions.Sessions("xmb", store))
	engine.Use(func(c *gin.Context) {
		c.Set("base_path", basePath)
	})
	engine.Use(func(c *gin.Context) {
		uri := c.Request.RequestURI
		if strings.HasPrefix(uri, assetsBasePath) {
			c.Header("Cache-Control", "max-age=31536000")
		}
	})

	// init i18n — still used by backend strings (errors, log messages,
	// SubPage menu entries) even though the Go template engine is gone.
	err = locale.InitLocalizer(i18nFS)
	if err != nil {
		return nil, err
	}

	engine.Use(locale.LocalizerMiddleware())

	// `/assets/` serves the Vite-built bundle. In dev we pull from disk
	// so the Vite watcher's incremental rebuilds show up without
	// restarting the binary; in prod we serve the embedded dist FS
	// rooted at `dist/assets/`.
	var assetsFS fs.FS = &wrapDistFS{dist: distFS}
	if config.IsDebug() {
		assetsFS = os.DirFS("internal/web/dist/assets")
	}
	engine.Group(basePath+"assets", middleware.GzipStatic(assetsFS)).StaticFS("/", http.FS(assetsFS))

	// Hand the embedded `dist/` filesystem to the controller package
	// before any HTML-serving controller is constructed. Phase 8
	// cutover: every HTML route reads from internal/web/dist/ instead of
	// rendering a legacy template.
	controller.SetDistFS(distFS)

	g := engine.Group(basePath)

	s.index = controller.NewIndexController(g)
	s.panel = controller.NewPanelController(g)
	s.api = controller.NewAPIController(g)

	// Initialize WebSocket hub
	s.wsHub = websocket.NewHub()
	go s.wsHub.Run()

	s.ws = controller.NewWebSocketController(panel.NewWebSocketService(s.wsHub))
	g.GET("/ws", s.ws.HandleWebSocket)

	if s.agentHub != nil {
		s.agentWS = controller.NewAgentWSController(s.agentHub)
		g.GET("/"+agentPath+"/ws", s.agentWS.HandleWS)
		if basePath != "/" {
			engine.GET("/"+agentPath+"/ws", s.agentWS.HandleWS)
		}
	}

	subPath, spErr := s.settingService.GetSubPath()
	if spErr != nil || subPath == "" {
		subPath = "s"
	}
	s.sub = controller.NewSubController()
	engine.GET("/"+subPath+"/:subId", s.sub.HandleSub)
	if basePath != "/" {
		g.GET("/"+subPath+"/:subId", s.sub.HandleSub)
	}

	// Chrome DevTools endpoint for debugging web apps
	engine.GET("/.well-known/appspecific/com.chrome.devtools.json", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{})
	})

	// Let unknown panel document routes fall back to the SPA shell, while every
	// non-SPA miss still returns a hard 404.
	engine.NoRoute(func(c *gin.Context) {
		if s.panel.HandleNoRoutePanelSPA(c) {
			return
		}
		c.AbortWithStatus(http.StatusNotFound)
	})

	return engine, nil
}

// Background-job cadences. Centralized here as the single tuning surface; the
// values are unchanged from the historical hardcoded cron specs. Follow-up:
// make these configurable via settings, add per-tick jitter to de-synchronize
// fleet load, skip expensive jobs when no WebSocket clients are connected or
// node/xray state is unchanged, and export per-job duration/skipped/error
// counters.
const (
	cadenceXrayRunning       = "@every 1s"
	cadenceAgentSync         = "@every 3s"
	cadenceXrayRestart       = "@every 30s"
	cadenceLocalProbe        = "@every 30s"
	cadenceXrayTraffic       = "@every 5s"
	cadenceClientIPScan      = "@every 10s"
	cadenceForwardQuota      = "@every 1m"
	cadenceAgentUpgradeSweep = "@every 1m"
	cadenceNodeQuota         = "@every 5m"
	cadenceNodePeriodReset   = "0 5 0 * * *"
	cadenceXrayLogPrune      = "@every 10m"
)

// startTask schedules background jobs (Xray checks, traffic jobs, cron
// jobs) which the panel relies on for periodic maintenance and monitoring.
func (s *Server) startTask(restartXray bool) {
	if restartXray {
		err := s.xrayService.RestartXray(true)
		if err != nil {
			logger.Warning("start xray failed:", err)
		}
	}
	// Check whether xray is running every second
	_, _ = s.cron.AddJob(cadenceXrayRunning, job.NewCheckXrayRunningJob())

	// Check if xray needs to be restarted every 30 seconds
	_, _ = s.cron.AddFunc(cadenceXrayRestart, func() {
		s.xrayService.ApplyPendingRestart()
	})
	_, _ = s.cron.AddFunc(cadenceAgentSync, func() {
		s.nodeService.TriggerDirtyAgentSyncs()
	})

	go func() {
		time.Sleep(time.Second * 5)
		_, _ = s.cron.AddJob(cadenceXrayTraffic, xrayTrafficJob)
	}()

	_, _ = s.cron.AddJob(cadenceClientIPScan, job.NewCheckClientIpJob())
	_, _ = s.cron.AddJob(cadenceForwardQuota, job.NewForwardQuotaJob())
	_, _ = s.cron.AddFunc(cadenceAgentUpgradeSweep, func() {
		s.nodeService.ReconcileStaleAgentUpgrades()
	})
	_, _ = s.cron.AddJob(cadenceNodeQuota, job.NewNodeQuotaJob())
	_, _ = s.cron.AddJob(cadenceNodePeriodReset, job.NewNodePeriodResetJob())
	_, _ = s.cron.AddFunc(cadenceLocalProbe, func() {
		s.forwardService.ProbeLocalRelayForwards(s.ctx)
	})
	go func() {
		time.Sleep(8 * time.Second)
		s.nodeService.ReconcileStaleAgentUpgrades()
		job.NewNodePeriodResetJob().Run()
		job.NewNodeQuotaJob().Run()
	}()

	// check client ips from log file every day
	_, _ = s.cron.AddJob("@daily", job.NewClearLogsJob())
	_, _ = s.cron.AddJob(cadenceXrayLogPrune, job.NewPruneXrayLogsJob())
	_, _ = s.cron.AddJob("@hourly", job.NewWarpIpJob())

	// Inbound traffic reset jobs
	// Run every hour
	_, _ = s.cron.AddJob("@hourly", job.NewPeriodicTrafficResetJob("hourly"))
	// Run once a day, midnight
	_, _ = s.cron.AddJob("@daily", job.NewPeriodicTrafficResetJob("daily"))
	// Run once a week, midnight between Sat/Sun
	_, _ = s.cron.AddJob("@weekly", job.NewPeriodicTrafficResetJob("weekly"))
	// Run once a month, midnight, first of month
	_, _ = s.cron.AddJob("@monthly", job.NewPeriodicTrafficResetJob("monthly"))

	if mins := sys.MemoryReleaseIntervalMinutes(); mins > 0 {
		_, _ = s.cron.AddJob(fmt.Sprintf("@every %dm", mins), job.NewMemoryReleaseJob())
		go func() {
			time.Sleep(time.Minute)
			job.NewMemoryReleaseJob().Run()
		}()
	}
}

// Start initializes and starts the web server with configured settings, routes, and background jobs.
func (s *Server) Start() (err error) {
	return s.start(true)
}

func (s *Server) StartPanelOnly() (err error) {
	return s.start(false)
}

func (s *Server) start(restartXray bool) (err error) {
	// This is an anonymous function, no function name
	defer func() {
		if err != nil {
			_ = s.Stop()
		}
	}()

	loc, err := s.settingService.GetTimeLocation()
	if err != nil {
		return err
	}
	service.StartTrafficWriter()

	// SkipIfStillRunning stops a slow job (e.g. the 5s traffic poll on a large
	// install) from overlapping itself: two concurrent runs of the same job race
	// the shared xrayAPI — leaking a grpc connection — and the StatsLastValues
	// map, whose concurrent write is a fatal runtime throw cron.Recover can't
	// catch. cron.Recover then logs any panic and keeps the scheduler alive.
	s.cron = cron.New(
		cron.WithLocation(loc),
		cron.WithSeconds(),
		cron.WithChain(
			cron.SkipIfStillRunning(cron.DiscardLogger),
			cron.Recover(cron.PrintfLogger(cronPanicLogger{})),
		),
	)
	s.cron.Start()

	// Wire the inbound-runtime manager once so InboundService can route
	// add/update/delete to either the local xray or a remote node panel.
	// The closures bridge into XrayService (which owns the running xray
	// process state) without forcing the runtime package to import service.
	if _, keyErr := s.settingService.GetOrCreateMasterEd25519Key(); keyErr != nil {
		return keyErr
	}
	s.agentHub = agenthub.NewHub(agenthub.Hooks{
		Authenticate: s.nodeService.AuthenticateAgentToken,
		MasterKey:    s.settingService.GetOrCreateMasterEd25519Key,
		OnHello:      s.nodeService.HandleAgentHello,
		OnHeartbeat:  s.nodeService.HandleAgentHeartbeat,
		OnTraffic:    s.nodeService.HandleAgentTraffic,
		OnProbe:      s.nodeService.HandleAgentProbe,
		OnOffline:    s.nodeService.HandleAgentOffline,
		SyncNode:     s.nodeService.SyncAgentNode,
	})
	agenthub.SetGlobal(s.agentHub)
	s.nodeService.RestoreLocalMasterFirewallOnBoot()

	mgr := runtime.NewManager(s.xrayService.LocalRuntimeDeps())
	mgr.SetAgentDispatcher(s.agentHub)
	runtime.SetManager(mgr)

	engine, err := s.initRouter()
	if err != nil {
		return err
	}

	certFile, err := s.settingService.GetCertFile()
	if err != nil {
		return err
	}
	keyFile, err := s.settingService.GetKeyFile()
	if err != nil {
		return err
	}
	listen, err := s.settingService.GetListen()
	if err != nil {
		return err
	}
	port, err := s.settingService.GetPort()
	if err != nil {
		return err
	}
	if envPort, configured, envErr := config.GetPortOverride(); configured {
		_, portKey, _ := config.LookupEnvWithKey("PORT")
		if portKey == "" {
			portKey = "XMB_PORT"
		}
		if envErr != nil {
			logger.Warning("Ignoring invalid "+portKey+"; using configured web port:", port, envErr)
		} else {
			port = envPort
			logger.Info("Using "+portKey+" override for web panel port:", port)
		}
	}
	listenAddr := net.JoinHostPort(listen, strconv.Itoa(port))
	listener, err := netpolicy.ListenTCP(context.Background(), listenAddr)
	if err != nil {
		return err
	}
	listener = network.NewLimitListener(listener, network.MaxPanelConns, network.MaxPanelConnsPerSource)
	if certFile != "" || keyFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err == nil {
			c := &tls.Config{
				Certificates: []tls.Certificate{cert},
			}
			listener = network.NewAutoHttpsListener(listener)
			listener = tls.NewListener(listener, c)
			logger.Info("Web server running HTTPS on", listener.Addr())
		} else {
			logger.Error("Error loading certificates:", err)
			logger.Info("Web server running HTTP on", listener.Addr())
		}
	} else {
		logger.Info("Web server running HTTP on", listener.Addr())
	}
	s.listener = listener

	s.httpServer = &http.Server{
		Handler:           engine,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		network.ServeHTTP(s.httpServer, listener, "Panel")
	}()

	s.startTask(restartXray)

	return nil
}

func (s *Server) Stop() error {
	return s.stop(true)
}

func (s *Server) StopPanelOnly() error {
	return s.stop(false)
}

func (s *Server) stop(stopXray bool) error {
	s.cancel()
	if stopXray {
		_ = s.xrayService.StopXray()
	}
	if s.cron != nil {
		s.cron.Stop()
	}
	if stopXray {
		service.StopTrafficWriter()
	}
	// Gracefully stop WebSocket hub
	if s.wsHub != nil {
		s.wsHub.Stop()
	}
	if s.agentHub != nil {
		agenthub.SetGlobal(nil)
		s.agentHub.Stop()
	}
	var err1 error
	var err2 error
	if s.httpServer != nil {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		err1 = s.httpServer.Shutdown(shutdownCtx)
	}
	if s.listener != nil {
		err2 = s.listener.Close()
	}
	return common.Combine(err1, err2)
}

// GetCtx returns the server's context for cancellation and deadline management.
func (s *Server) GetCtx() context.Context {
	return s.ctx
}

// GetCron returns the server's cron scheduler instance.
func (s *Server) GetCron() *cron.Cron {
	return s.cron
}

// GetWSHub returns the WebSocket hub instance.
func (s *Server) GetWSHub() any {
	return s.wsHub
}

func (s *Server) RestartXray() error {
	return s.xrayService.RestartXray(true)
}
