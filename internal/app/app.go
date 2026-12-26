package app

import (
	"context"
	"os"
	"sync"
	"sync/atomic"

	"github.com/fdefilippo/resman/cgroup"
	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/database"
	"github.com/fdefilippo/resman/internal/operationgate"
	"github.com/fdefilippo/resman/internal/reportsocket"
	"github.com/fdefilippo/resman/logging"
	"github.com/fdefilippo/resman/mcp"
	"github.com/fdefilippo/resman/metrics"
	"github.com/fdefilippo/resman/state"
)

type appLogger interface {
	Debug(string, ...interface{})
	Info(string, ...interface{})
	Warn(string, ...interface{})
	Error(string, ...interface{})
	InfoChecked(string, ...interface{}) error
}

type configWatcher interface {
	IsRunning() bool
	Reload(context.Context) error
	ForceReload(context.Context) error
	Stop() error
}

// App contains the daemon runtime components.
type App struct {
	phase             atomic.Uint32
	databaseRequested bool
	cfg               *config.Config
	configPath        string
	ctx               context.Context
	cancel            context.CancelFunc
	sigChan           <-chan os.Signal
	logger            appLogger
	err               error
	cfgMu             sync.RWMutex
	psiMu             sync.RWMutex
	shutdownDeadline  shutdownDeadlineState

	cgroupMgr          *cgroup.Manager
	metricsCollector   *metrics.Collector
	cpuSamplingCadence cpuSamplingCadenceSink
	dbManager          *database.DatabaseManager
	prometheusExporter *metrics.PrometheusExporter
	stateManager       *state.Manager
	configWatcher      configWatcher
	mcpServer          *mcp.Server
	reportGate         operationgate.Gate // Orders report configuration; guards reportServer until the daemon runs.
	reportServer       *reportsocket.Server
	reportReader       atomic.Pointer[database.ReportReader] // Nil without history; replaced under reportGate.
	psiWatcher         *cgroup.PSIWatcher
	psiEvents          <-chan cgroup.PSIEvent
	psiEventDriven     bool
	configReloaded     chan struct{}
	notifyReady        func() error
	systemdAdapters    systemdAdapterConstructors
}

func (a *App) currentConfig() *config.Config {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.cfg
}

func (a *App) setCurrentConfig(cfg *config.Config) {
	a.cfgMu.Lock()
	a.cfg = cfg
	a.cfgMu.Unlock()
}

// NewApp constructs the daemon application from its runtime dependencies.
func NewApp(cfg *config.Config, configPath string, ctx context.Context, cancel context.CancelFunc, sigChan <-chan os.Signal, logger *logging.Logger) *App {
	return &App{
		cfg:               cfg,
		databaseRequested: cfg.MetricsDBEnabled,
		configPath:        configPath,
		ctx:               ctx,
		cancel:            cancel,
		sigChan:           sigChan,
		logger:            logger,
		configReloaded:    make(chan struct{}, 1),
		notifyReady:       notifySystemdReady,
	}
}
