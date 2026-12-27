package monitor

import (
	"FlapAlerted/analyze"
	"FlapAlerted/config"
	"context"
	"log/slog"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
)

var (
	moduleList     = make([]Module, 0)
	modulesStarted atomic.Bool
)

type Module interface {
	// Name returns the Module name
	Name() string

	// OnStart is called before the monitoring starts
	// Implementation should check if it needs to receive events.
	// True must be returned to subscribe to events.
	// Background goroutines may be spawned here if needed and added to the wait group.
	// They must be terminated upon context cancellation.
	OnStart(ctx context.Context, wg *sync.WaitGroup, logger *slog.Logger) bool

	// OnEvent is called when a flap event occurs.
	// Runs inside a worker goroutine.
	// This is only called if OnStart() returned true.
	OnEvent(event analyze.FlapEvent, isStart bool)
}

type moduleWorker struct {
	impl      Module
	eventChan chan []analyze.FlapEventNotification
}

func (w *moduleWorker) run() {
	for {
		events, ok := <-w.eventChan
		if !ok {
			return
		}
		for _, e := range events {
			w.impl.OnEvent(e.Event, e.IsStart)
		}
	}
}

func modulesHandler(c <-chan []analyze.FlapEventNotification) {
	modulesStarted.Store(true)

	modulesWG := &sync.WaitGroup{}
	defer modulesWG.Wait()
	modulesCtx, modulesCancel := context.WithCancel(context.Background())
	defer modulesCancel()

	logLevel := slog.LevelInfo
	if config.GlobalConf.Debug {
		logLevel = slog.LevelDebug
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level:     logLevel,
		AddSource: logLevel == slog.LevelDebug,
	}))

	workerList := make([]*moduleWorker, 0)
	for _, m := range moduleList {
		subscribeToEvents := m.OnStart(modulesCtx, modulesWG, logger.With("module", m.Name()))
		if subscribeToEvents {
			worker := &moduleWorker{
				impl:      m,
				eventChan: make(chan []analyze.FlapEventNotification, 3),
			}
			go worker.run()
			workerList = append(workerList, worker)
		}
	}

	defer func() {
		// Cleanup
		for _, w := range workerList {
			close(w.eventChan)
		}
	}()

	for {
		events, ok := <-c
		if !ok {
			return
		}
		for _, w := range workerList {
			select {
			case w.eventChan <- events:
			default:
				slog.Warn("Modules cannot keep up with event notifications", "module", w.impl.Name())
			}
		}
	}
}

func RegisterModule(module Module) {
	if modulesStarted.Load() {
		slog.Error("cannot register module", "name", module.Name())
		return
	}
	moduleList = append(moduleList, module)
}

func GetRegisteredModuleNames() []string {
	moduleNameList := make([]string, len(moduleList))
	for i := range moduleList {
		moduleNameList[i] = moduleList[i].Name()
	}
	return moduleNameList
}

// -- Providers --

type HistoricalEventKey struct {
	Prefix    netip.Prefix
	Timestamp int64
}

type HistoricalEventMeta struct {
	AvgChangeRate   *float64
	AvgChangeRate60 *float64
}

type HistoricalEvent struct {
	HistoricalEventKey
	HistoricalEventMeta
}

type HistoryProvider interface {
	// GetHistoricalEvent returns the corresponding event to a HistoricalEventKey.
	// If the event was not found, it returns nil and not an error.
	GetHistoricalEvent(m HistoricalEventKey) (*analyze.FlapEvent, error)
	// GetHistoricalEventLatest returns the most recent event for a prefix along with its HistoricalEventKey.
	// If no event was found, it returns nil and not an error.
	GetHistoricalEventLatest(prefix netip.Prefix) (*analyze.FlapEvent, HistoricalEventKey, error)
	// GetHistoricalEventList returns the list of available past events. It is sorted newest first.
	GetHistoricalEventList() ([]HistoricalEvent, error)
	// ActiveHistoryProvider returns true if the history provider is enabled.
	ActiveHistoryProvider() bool
}

func GetHistoryProvider() HistoryProvider {
	for _, m := range moduleList {
		if hp, ok := m.(HistoryProvider); ok {
			if hp.ActiveHistoryProvider() {
				return hp
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------------------------------------------------

type Capabilities struct {
	Version                  string
	Modules                  []string
	HistoryProviderAvailable bool
	UserParameters           UserParameters
}

type UserParameters struct {
	RouteChangeCounter       int
	OverThresholdTarget      int
	UnderThresholdTarget     int
	ExpiryRouteChangeCounter int
	MaxPathHistory           int
	AddPath                  bool
}

func GetCapabilities() Capabilities {
	return Capabilities{
		Version:                  programVersion,
		Modules:                  GetRegisteredModuleNames(),
		HistoryProviderAvailable: GetHistoryProvider() != nil,
		UserParameters: UserParameters{
			RouteChangeCounter:       config.GlobalConf.RouteChangeCounter,
			OverThresholdTarget:      config.GlobalConf.OverThresholdTarget,
			UnderThresholdTarget:     config.GlobalConf.UnderThresholdTarget,
			ExpiryRouteChangeCounter: config.GlobalConf.ExpiryRouteChangeCounter,
			MaxPathHistory:           config.GlobalConf.MaxPathHistory,
			AddPath:                  config.GlobalConf.UseAddPath,
		},
	}
}
