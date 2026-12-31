package sorter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sw68uk/jmap-sorter/internal/config"
	"github.com/sw68uk/jmap-sorter/internal/jmap"
	"github.com/sw68uk/jmap-sorter/internal/rules"
	"github.com/sw68uk/jmap-sorter/internal/store"
)

const (
	ModeAuto       = "auto"
	ModeFull       = "full"
	ModeReorganize = "reorganize"

	EventSourceStopped = "stopped"

	maxCatchUpRounds = 3
)

var (
	ErrNoEnabledRules = errors.New("规则列表为空或没有启用的规则，无法执行扫描")
	ErrNotConfigured  = errors.New("尚未完成 JMAP 初始化配置")
	ErrMonitorRunning = errors.New("请先停止监控与轮询，再修改规则")
)

type JMAPClient interface {
	Session() jmap.Session
	Discover(ctx context.Context) (jmap.Session, error)
	GetMailboxes(ctx context.Context) ([]jmap.Mailbox, string, error)
	CreateMailbox(ctx context.Context, parentID, name string) (jmap.Mailbox, error)
	GetArchiveQueryState(ctx context.Context, archiveID string) (string, error)
	QueryPageAndGet(ctx context.Context, p jmap.QueryPageParams) (jmap.QueryPageResult, error)
	QueryChanges(ctx context.Context, archiveID, sinceQueryState string, maxChanges int) (jmap.QueryChangesResult, error)
	GetEmails(ctx context.Context, ids []string) ([]jmap.Email, string, error)
	MoveEmails(ctx context.Context, archiveID string, moves map[string]string) (jmap.EmailSetResult, error)
}

type Progress struct {
	Scanned        int `json:"scanned"`
	Matched        int `json:"matched"`
	Moved          int `json:"moved"`
	WouldMove      int `json:"wouldMove"`
	SkippedSame    int `json:"skippedSame"`
	CreatedFolders int `json:"createdFolders"`
	Failed         int `json:"failed"`
	CurrentFolder  string `json:"currentFolder,omitempty"`
}

type Status struct {
	Configured            bool      `json:"configured"`
	MonitoringEnabled     bool      `json:"monitoringEnabled"`
	EnabledRuleCount      int       `json:"enabledRuleCount"`
	Connected             bool      `json:"connected"`
	EventSourceStatus     string    `json:"eventSourceStatus"`
	ArchiveID             string    `json:"archiveId"`
	ArchiveName           string    `json:"archiveName"`
	ArchiveFolders        []string  `json:"archiveFolders"`
	Running               bool      `json:"running"`
	RunMode               string    `json:"runMode"`
	RunDryRun             bool      `json:"runDryRun"`
	RunSourcePath         string    `json:"runSourcePath,omitempty"`
	GlobalDryRun          bool      `json:"globalDryRun"`
	NeedsFullScan         bool      `json:"needsFullScan"`
	RulesRevision         int64     `json:"rulesRevision"`
	AllowedTargets        []string  `json:"allowedTargets"`
	ConfiguredBatchSize   int       `json:"configuredBatchSize"`
	BatchSizeConfigured   bool      `json:"batchSizeConfigured"`
	ServerMaxObjectsInGet int       `json:"serverMaxObjectsInGet"`
	ServerMaxObjectsInSet int       `json:"serverMaxObjectsInSet"`
	ServerMaxBatch        int       `json:"serverMaxBatch"`
	EffectiveBatchSize    int       `json:"effectiveBatchSize"`
	ShowBatchSizeHint     bool      `json:"showBatchSizeHint"`
	Progress              Progress  `json:"progress"`
	LastScanAt            time.Time `json:"lastScanAt"`
	LastScanDurationMs    int64     `json:"lastScanDurationMs"`
	NextScanAt            time.Time `json:"nextScanAt"`
	LastError             string    `json:"lastError"`
	LastResult            string    `json:"lastResult"`
}

type triggerReq struct {
	mode       string
	dryRun     bool
	sourcePath string
}

type Sorter struct {
	cfg    config.Config
	client JMAPClient
	store  *store.Store
	logger *slog.Logger

	mu                sync.Mutex
	rootCtx           context.Context
	monitoringEnabled bool
	monitorCancel     context.CancelFunc
	monitorDoneCh     chan struct{}
	running           bool
	runMode           string
	runDryRun         bool
	runSourcePath     string
	scanCancel        context.CancelFunc
	pending           *triggerReq
	progress          Progress
	connected         bool
	eventSourceStatus string
	archiveID         string
	archiveName       string
	archiveFolders    []string
	nextScanAt        time.Time
	lastError         string
	lastResult        string
	serverMaxGet      int
	serverMaxSet      int
	serverMaxBatch    int
	effectiveBatch    int
	showBatchHint     bool
	scanDoneCh        chan struct{}
	eventSourceRunner func(ctx context.Context, onStatus func(string), onEmailState func(string))
}

func New(cfg config.Config, client JMAPClient, st *store.Store, logger *slog.Logger) *Sorter {
	if logger == nil {
		logger = slog.Default()
	}
	esStatus := jmap.EventSourceDisabled
	if cfg.JMAPEventSource {
		esStatus = EventSourceStopped
	}
	s := &Sorter{
		cfg:               cfg,
		client:            client,
		store:             st,
		logger:            logger,
		rootCtx:           context.Background(),
		eventSourceStatus: esStatus,
		effectiveBatch:    cfg.BatchSize,
	}
	if rc, ok := client.(*jmap.Client); ok {
		s.eventSourceRunner = rc.RunEventSource
	}
	return s
}

func (s *Sorter) Reconfigure(cfg config.Config, client JMAPClient) {
	s.StopMonitor()
	_ = s.Wait(context.Background())

	s.mu.Lock()
	s.cfg = cfg
	s.client = client
	s.eventSourceRunner = nil
	if rc, ok := client.(*jmap.Client); ok {
		s.eventSourceRunner = rc.RunEventSource
	}
	s.connected = false
	s.archiveID = ""
	s.archiveName = ""
	s.archiveFolders = nil
	s.serverMaxGet = 0
	s.serverMaxSet = 0
	s.serverMaxBatch = 0
	s.effectiveBatch = cfg.BatchSize
	s.showBatchHint = false
	s.lastError = ""
	if cfg.JMAPEventSource {
		s.eventSourceStatus = EventSourceStopped
	} else {
		s.eventSourceStatus = jmap.EventSourceDisabled
	}
	s.mu.Unlock()
}

func (s *Sorter) EnabledRuleCount() int {
	_, list := s.store.GetRules()
	n := 0
	for _, r := range list {
		if r.Enabled {
			n++
		}
	}
	return n
}

func (s *Sorter) IsMonitoring() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.monitoringEnabled
}

func (s *Sorter) StartMonitor() error {
	if s.EnabledRuleCount() == 0 {
		return ErrNoEnabledRules
	}

	s.mu.Lock()
	if s.client == nil {
		s.mu.Unlock()
		return ErrNotConfigured
	}
	if s.monitoringEnabled {
		s.mu.Unlock()
		return nil
	}
	rootCtx := s.rootCtx
	cfg := s.cfg
	runner := s.eventSourceRunner
	monCtx, monCancel := context.WithCancel(rootCtx)
	doneCh := make(chan struct{})
	s.monitoringEnabled = true
	s.monitorCancel = monCancel
	s.monitorDoneCh = doneCh
	if cfg.JMAPEventSource && runner != nil {
		s.eventSourceStatus = jmap.EventSourceConnecting
	} else {
		s.eventSourceStatus = jmap.EventSourceDisabled
	}
	s.mu.Unlock()

	go s.monitorLoop(monCtx, doneCh, cfg, runner)
	s.Trigger(ModeAuto, cfg.DryRun)
	return nil
}

func (s *Sorter) StopMonitor() {
	s.mu.Lock()
	wasMonitoring := s.monitoringEnabled
	monCancel := s.monitorCancel
	monDone := s.monitorDoneCh
	scanCancel := s.scanCancel
	s.monitoringEnabled = false
	s.monitorCancel = nil
	s.monitorDoneCh = nil
	s.pending = nil
	s.nextScanAt = time.Time{}
	if s.cfg.JMAPEventSource {
		s.eventSourceStatus = EventSourceStopped
	} else {
		s.eventSourceStatus = jmap.EventSourceDisabled
	}
	s.mu.Unlock()

	if monCancel != nil {
		monCancel()
	}
	if scanCancel != nil {
		scanCancel()
	}
	if wasMonitoring && monDone != nil {
		<-monDone
	}
}

func (s *Sorter) monitorLoop(ctx context.Context, doneCh chan struct{}, cfg config.Config, runner func(context.Context, func(string), func(string))) {
	defer close(doneCh)

	if cfg.JMAPEventSource && runner != nil {
		wakeCh := make(chan struct{}, 1)
		go func() {
			var debounceTimer *time.Timer
			defer func() {
				if debounceTimer != nil {
					debounceTimer.Stop()
				}
			}()
			for {
				select {
				case <-ctx.Done():
					return
				case <-wakeCh:
					if cfg.EventSourceDebounce <= 0 {
						s.Trigger(ModeAuto, cfg.DryRun)
						continue
					}
					if debounceTimer == nil {
						debounceTimer = time.NewTimer(cfg.EventSourceDebounce)
					} else {
						if !debounceTimer.Stop() {
							select {
							case <-debounceTimer.C:
							default:
							}
						}
						debounceTimer.Reset(cfg.EventSourceDebounce)
					}
				case <-timerChan(debounceTimer):
					s.Trigger(ModeAuto, cfg.DryRun)
				}
			}
		}()

		go runner(ctx, func(status string) {
			if ctx.Err() != nil {
				return
			}
			s.SetEventSourceStatus(status)
			if status == jmap.EventSourceUnsupported {
				s.logger.Info("JMAP EventSource unsupported; continuing with periodic polling")
			}
		}, func(_ string) {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		})
	}

	interval := cfg.ScanInterval
	if interval <= 0 {
		interval = config.DefaultScanInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	s.SetNextScanAt(time.Now().Add(interval))

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.EnabledRuleCount() == 0 {
				go s.StopMonitor()
				return
			}
			s.SetNextScanAt(time.Now().Add(interval))
			s.Trigger(ModeAuto, cfg.DryRun)
		}
	}
}

func timerChan(t *time.Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C
}

func (s *Sorter) SetRootContext(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rootCtx = ctx
}

func (s *Sorter) SetEventSourceStatus(status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eventSourceStatus = status
}

func (s *Sorter) SetNextScanAt(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextScanAt = t
}

func (s *Sorter) Status() Status {
	rev, list := s.store.GetRules()
	enabledCount := 0
	for _, r := range list {
		if r.Enabled {
			enabledCount++
		}
	}
	st := s.store.GetState()

	s.mu.Lock()
	defer s.mu.Unlock()

	lastErr := s.lastError
	if lastErr == "" {
		lastErr = st.LastError
	}

	allowed := make([]string, len(s.cfg.AllowedTargets))
	copy(allowed, s.cfg.AllowedTargets)
	folders := make([]string, len(s.archiveFolders))
	copy(folders, s.archiveFolders)

	return Status{
		Configured:            s.client != nil,
		MonitoringEnabled:     s.monitoringEnabled,
		EnabledRuleCount:      enabledCount,
		Connected:             s.connected,
		EventSourceStatus:     s.eventSourceStatus,
		ArchiveID:             s.archiveID,
		ArchiveName:           s.archiveName,
		ArchiveFolders:        folders,
		Running:               s.running,
		RunMode:               s.runMode,
		RunDryRun:             s.runDryRun,
		RunSourcePath:         s.runSourcePath,
		GlobalDryRun:          s.cfg.DryRun,
		NeedsFullScan:         st.NeedsFullScan || st.RulesRevision != rev,
		RulesRevision:         rev,
		AllowedTargets:        allowed,
		ConfiguredBatchSize:   s.cfg.BatchSize,
		BatchSizeConfigured:   s.cfg.BatchSizeConfigured,
		ServerMaxObjectsInGet: s.serverMaxGet,
		ServerMaxObjectsInSet: s.serverMaxSet,
		ServerMaxBatch:        s.serverMaxBatch,
		EffectiveBatchSize:    s.effectiveBatch,
		ShowBatchSizeHint:     s.showBatchHint,
		Progress:              s.progress,
		LastScanAt:            st.LastScanAt,
		LastScanDurationMs:    st.LastScanDurationMs,
		NextScanAt:            s.nextScanAt,
		LastError:             lastErr,
		LastResult:            s.lastResult,
	}
}

func (s *Sorter) updateBatchLimitsLocked(sess jmap.Session) {
	s.serverMaxGet = sess.MaxObjectsInGet
	s.serverMaxSet = sess.MaxObjectsInSet
	s.serverMaxBatch = sess.ServerMaxBatch()

	if s.cfg.BatchSizeConfigured {
		eff := s.cfg.BatchSize
		if s.serverMaxBatch > 0 && s.serverMaxBatch < eff {
			eff = s.serverMaxBatch
		}
		s.effectiveBatch = eff
		s.showBatchHint = s.serverMaxBatch > s.cfg.BatchSize
		return
	}

	if s.serverMaxBatch > 0 {
		s.effectiveBatch = s.serverMaxBatch
	} else {
		s.effectiveBatch = config.DefaultBatchSizeFallback
	}
	s.showBatchHint = false
}

// ComputeBatchSize calculates effective batch size and whether to show the Web UI hint.
func ComputeBatchSize(configured int, isConfigured bool, serverMaxBatch int) (effective int, showHint bool) {
	if isConfigured {
		effective = configured
		if serverMaxBatch > 0 && serverMaxBatch < effective {
			effective = serverMaxBatch
		}
		return effective, serverMaxBatch > configured
	}
	if serverMaxBatch > 0 {
		return serverMaxBatch, false
	}
	return config.DefaultBatchSizeFallback, false
}

// RunOnce executes a single scan synchronously (used by CLI --once and tests).
func (s *Sorter) RunOnce(ctx context.Context, mode string, dryRun bool) error {
	return s.RunOnceWithScope(ctx, mode, dryRun, "")
}

// RunOnceWithScope executes a single scan synchronously with an optional Archive subtree scope for reorganize mode.
func (s *Sorter) RunOnceWithScope(ctx context.Context, mode string, dryRun bool, sourcePath string) error {
	if s.EnabledRuleCount() == 0 {
		return ErrNoEnabledRules
	}
	mode = normalizeMode(mode)

	s.mu.Lock()
	if s.client == nil {
		s.mu.Unlock()
		return ErrNotConfigured
	}
	if s.cfg.DryRun {
		dryRun = true
	}
	if s.running {
		s.mu.Unlock()
		return errors.New("scan already running")
	}
	scanCtx, cancel := context.WithCancel(ctx)
	s.running = true
	s.runMode = mode
	s.runDryRun = dryRun
	s.runSourcePath = sourcePath
	s.scanCancel = cancel
	s.progress = Progress{}
	s.scanDoneCh = make(chan struct{})
	doneCh := s.scanDoneCh
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		s.running = false
		s.runSourcePath = ""
		s.scanCancel = nil
		close(doneCh)
		s.mu.Unlock()
	}()

	return s.executeScan(scanCtx, mode, dryRun, sourcePath)
}

// Trigger schedules a scan in the background (coalescing concurrent requests under single-flight semantics).
func (s *Sorter) Trigger(mode string, dryRun bool) bool {
	return s.TriggerWithScope(mode, dryRun, "")
}

// TriggerWithScope schedules a scan with an optional Archive subtree scope for reorganize mode.
func (s *Sorter) TriggerWithScope(mode string, dryRun bool, sourcePath string) bool {
	if s.EnabledRuleCount() == 0 {
		return false
	}
	mode = normalizeMode(mode)

	s.mu.Lock()
	if s.client == nil {
		s.mu.Unlock()
		return false
	}
	if s.cfg.DryRun {
		dryRun = true
	}
	req := triggerReq{mode: mode, dryRun: dryRun, sourcePath: sourcePath}
	if s.running {
		s.pending = mergeTrigger(s.pending, req)
		s.mu.Unlock()
		return false
	}
	rootCtx := s.rootCtx
	scanCtx, cancel := context.WithCancel(rootCtx)
	s.running = true
	s.runMode = req.mode
	s.runDryRun = req.dryRun
	s.runSourcePath = req.sourcePath
	s.scanCancel = cancel
	s.progress = Progress{}
	doneCh := make(chan struct{})
	s.scanDoneCh = doneCh
	s.mu.Unlock()

	go s.runLoop(rootCtx, scanCtx, cancel, doneCh, req)
	return true
}

// NotifyRulesChanged cancels any active scan, marks a full scan required, and restarts only if monitoring is active and rules exist.
func (s *Sorter) NotifyRulesChanged() {
	st := s.store.GetState()
	st.NeedsFullScan = true
	_ = s.store.SaveState(st)

	hasRules := s.EnabledRuleCount() > 0

	s.mu.Lock()
	cancel := s.scanCancel
	wasRunning := s.running
	monitoring := s.monitoringEnabled
	hasClient := s.client != nil
	req := triggerReq{mode: ModeFull, dryRun: s.cfg.DryRun}

	if !hasRules || !hasClient {
		s.pending = nil
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}

	if wasRunning {
		if monitoring {
			s.pending = &req
			s.lastResult = "规则已更新，正在中止当前扫描并准备以新规则重启全量扫描"
		} else {
			s.pending = nil
			s.lastResult = "规则已更新，已中止当前手动扫描"
		}
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}

	if !monitoring {
		s.lastResult = "规则已保存，点击「开始监控与轮询」或手动执行扫描生效"
		s.mu.Unlock()
		return
	}

	rootCtx := s.rootCtx
	scanCtx, newCancel := context.WithCancel(rootCtx)
	s.running = true
	s.runMode = req.mode
	s.runDryRun = req.dryRun
	s.scanCancel = newCancel
	s.progress = Progress{}
	doneCh := make(chan struct{})
	s.scanDoneCh = doneCh
	s.mu.Unlock()

	go s.runLoop(rootCtx, scanCtx, newCancel, doneCh, req)
}

// Wait waits for any active scan loop to finish (useful in tests and graceful shutdown).
func (s *Sorter) Wait(ctx context.Context) error {
	for {
		s.mu.Lock()
		running := s.running
		ch := s.scanDoneCh
		s.mu.Unlock()
		if !running || ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Sorter) runLoop(rootCtx, scanCtx context.Context, cancel context.CancelFunc, doneCh chan struct{}, current triggerReq) {
	defer func() {
		cancel()
		s.mu.Lock()
		s.running = false
		s.scanCancel = nil
		close(doneCh)
		s.mu.Unlock()
	}()

	for {
		err := s.executeScan(scanCtx, current.mode, current.dryRun, current.sourcePath)
		cancel()

		if err != nil {
			if errors.Is(err, context.Canceled) && rootCtx.Err() == nil {
				s.logger.Info("scan canceled for restart with updated rules")
			} else if errors.Is(err, context.Canceled) && rootCtx.Err() != nil {
				return
			} else {
				s.logger.Error("scan failed", "mode", current.mode, "dryRun", current.dryRun, "err", err)
			}
		}

		s.mu.Lock()
		if rootCtx.Err() != nil || s.pending == nil {
			s.pending = nil
			s.runSourcePath = ""
			s.mu.Unlock()
			return
		}
		next := *s.pending
		s.pending = nil
		scanCtx, cancel = context.WithCancel(rootCtx)
		s.runMode = next.mode
		s.runDryRun = next.dryRun
		s.runSourcePath = next.sourcePath
		s.scanCancel = cancel
		s.progress = Progress{}
		s.mu.Unlock()
		current = next
	}
}

func mergeTrigger(existing *triggerReq, incoming triggerReq) *triggerReq {
	if existing == nil {
		cp := incoming
		return &cp
	}
	merged := *existing
	if modeRank(incoming.mode) > modeRank(merged.mode) {
		merged.mode = incoming.mode
		merged.sourcePath = incoming.sourcePath
	} else if incoming.mode == ModeReorganize && merged.mode == ModeReorganize && incoming.sourcePath == "" {
		// Whole Archive subtree subsumes a narrower subfolder scope.
		merged.sourcePath = ""
	}
	if !incoming.dryRun {
		merged.dryRun = false
	}
	return &merged
}

func modeRank(mode string) int {
	switch mode {
	case ModeReorganize:
		return 3
	case ModeFull:
		return 2
	default:
		return 1
	}
}

func normalizeMode(mode string) string {
	switch mode {
	case ModeFull, ModeReorganize:
		return mode
	default:
		return ModeAuto
	}
}

func (s *Sorter) executeScan(ctx context.Context, mode string, dryRun bool, sourcePath string) error {
	start := time.Now()
	s.mu.Lock()
	client := s.client
	allowedTargets := append([]string(nil), s.cfg.AllowedTargets...)
	s.mu.Unlock()
	if client == nil {
		return ErrNotConfigured
	}
	sess, err := client.Discover(ctx)
	if err != nil {
		s.recordError(err, dryRun)
		return err
	}

	s.mu.Lock()
	s.connected = true
	s.updateBatchLimitsLocked(sess)
	batchSize := s.effectiveBatch
	s.mu.Unlock()

	mailboxes, _, err := client.GetMailboxes(ctx)
	if err != nil {
		s.recordError(err, dryRun)
		return err
	}
	archive, err := jmap.FindArchive(mailboxes)
	if err != nil {
		s.recordError(err, dryRun)
		return err
	}

	subtree := collectArchiveSubtree(archive.ID, mailboxes)
	folderPaths := make([]string, len(subtree))
	for i, f := range subtree {
		folderPaths[i] = f.path
	}

	s.mu.Lock()
	s.archiveID = archive.ID
	s.archiveName = archive.Name
	s.archiveFolders = folderPaths
	s.mu.Unlock()

	folders := newFolderResolver(client, archive.ID, mailboxes, allowedTargets)

	startRulesRev, ruleList := s.store.GetRules()
	matcher := rules.NewMatcher(ruleList)
	st := s.store.GetState()

	var finalQueryState string
	var stateCleared bool
	var updateRootState bool
	var prog Progress

	if mode == ModeReorganize {
		scoped, includesRoot, scopeErr := filterSubtreeScope(subtree, sourcePath)
		if scopeErr != nil {
			s.recordError(scopeErr, dryRun)
			return scopeErr
		}
		finalQueryState, prog, stateCleared, err = s.runReorganize(ctx, client, scoped, batchSize, matcher, folders, dryRun)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return err
			}
			s.recordError(err, dryRun)
			return err
		}
		updateRootState = includesRoot
	} else {
		doFull := mode == ModeFull || st.QueryState == "" || st.NeedsFullScan || st.RulesRevision != startRulesRev
		updateRootState = true

		if !doFull {
			var fellBack bool
			finalQueryState, prog, fellBack, err = s.runIncremental(ctx, client, archive.ID, "Archive", st.QueryState, batchSize, matcher, folders, dryRun)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return err
				}
				s.recordError(err, dryRun)
				return err
			}
			if fellBack {
				doFull = true
			}
		}

		if doFull {
			finalQueryState, prog, stateCleared, err = s.runFull(ctx, client, archive.ID, "Archive", batchSize, matcher, folders, dryRun, &prog)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return err
				}
				s.recordError(err, dryRun)
				return err
			}
		}
	}

	if ctx.Err() != nil {
		return ctx.Err()
	}

	durationMs := time.Since(start).Milliseconds()

	s.mu.Lock()
	s.progress = prog
	s.lastError = ""
	if dryRun {
		if mode == ModeReorganize {
			s.lastResult = fmt.Sprintf("重整 Dry-run 完成：扫描 %d，命中 %d，拟重新分类 %d，已在目标目录跳过 %d，拟建文件夹 %d", prog.Scanned, prog.Matched, prog.WouldMove, prog.SkippedSame, prog.CreatedFolders)
		} else {
			s.lastResult = fmt.Sprintf("Dry-run 完成：扫描 %d，命中 %d，拟移动 %d，拟建文件夹 %d", prog.Scanned, prog.Matched, prog.WouldMove, prog.CreatedFolders)
		}
	} else {
		if mode == ModeReorganize {
			s.lastResult = fmt.Sprintf("重整完成：扫描 %d，命中 %d，已移动 %d，已在目标目录跳过 %d，新建文件夹 %d，失败 %d", prog.Scanned, prog.Matched, prog.Moved, prog.SkippedSame, prog.CreatedFolders, prog.Failed)
		} else {
			s.lastResult = fmt.Sprintf("扫描完成：扫描 %d，命中 %d，已移动 %d，新建文件夹 %d，失败 %d", prog.Scanned, prog.Matched, prog.Moved, prog.CreatedFolders, prog.Failed)
		}
	}
	s.mu.Unlock()

	if dryRun {
		return nil
	}

	latestRev, _ := s.store.GetRules()
	newState := s.store.GetState()
	newState.LastScanAt = time.Now()
	newState.LastScanDurationMs = durationMs
	newState.LastError = ""

	if updateRootState {
		if latestRev != startRulesRev {
			newState.NeedsFullScan = true
		} else if stateCleared {
			newState.QueryState = ""
			newState.NeedsFullScan = true
		} else {
			newState.QueryState = finalQueryState
			newState.RulesRevision = startRulesRev
			newState.NeedsFullScan = false
		}
	}
	return s.store.SaveState(newState)
}

func (s *Sorter) recordError(err error, dryRun bool) {
	if errors.Is(err, context.Canceled) {
		return
	}
	msg := err.Error()
	s.mu.Lock()
	s.lastError = msg
	s.connected = !strings.Contains(msg, "jmap session")
	s.mu.Unlock()

	if !dryRun {
		st := s.store.GetState()
		st.LastError = msg
		_ = s.store.SaveState(st)
	}
}

func (s *Sorter) setProgress(p Progress) {
	s.mu.Lock()
	s.progress = p
	s.mu.Unlock()
}

func (s *Sorter) runIncremental(
	ctx context.Context,
	client JMAPClient,
	archiveID string,
	sourcePath string,
	sinceState string,
	batchSize int,
	matcher *rules.Matcher,
	folders *folderResolver,
	dryRun bool,
) (string, Progress, bool, error) {
	var prog Progress

	latestState, err := client.GetArchiveQueryState(ctx, archiveID)
	if err != nil {
		return "", prog, false, err
	}
	if latestState == sinceState {
		return sinceState, prog, false, nil
	}

	qc, err := client.QueryChanges(ctx, archiveID, sinceState, batchSize)
	if errors.Is(err, jmap.ErrCannotCalculateChanges) || errors.Is(err, jmap.ErrTooManyChanges) {
		s.logger.Info("queryChanges unavailable; falling back to full scan", "reason", err.Error())
		return "", prog, true, nil
	}
	if err != nil {
		return "", prog, false, err
	}

	if len(qc.AddedIDs) > 0 {
		for i := 0; i < len(qc.AddedIDs); i += batchSize {
			if ctx.Err() != nil {
				return "", prog, false, ctx.Err()
			}
			end := min(i+batchSize, len(qc.AddedIDs))
			chunk := qc.AddedIDs[i:end]
			emails, _, err := client.GetEmails(ctx, chunk)
			if err != nil {
				return "", prog, false, err
			}
			if _, err := s.processBatch(ctx, client, archiveID, sourcePath, chunk, emails, matcher, folders, dryRun, &prog); err != nil {
				return "", prog, false, err
			}
			s.setProgress(prog)
		}
	}

	return qc.NewQueryState, prog, false, nil
}

func (s *Sorter) runReorganize(
	ctx context.Context,
	client JMAPClient,
	targets []archiveFolder,
	batchSize int,
	matcher *rules.Matcher,
	folders *folderResolver,
	dryRun bool,
) (string, Progress, bool, error) {
	var prog Progress
	var rootQueryState string
	var rootStateCleared bool

	for _, f := range targets {
		if ctx.Err() != nil {
			return "", prog, false, ctx.Err()
		}
		prog.CurrentFolder = f.path
		s.setProgress(prog)

		qs, _, cleared, err := s.runFull(ctx, client, f.id, f.path, batchSize, matcher, folders, dryRun, &prog)
		if err != nil {
			return "", prog, false, err
		}
		if f.path == "Archive" {
			rootQueryState = qs
			rootStateCleared = cleared
		}
	}

	prog.CurrentFolder = ""
	s.setProgress(prog)
	return rootQueryState, prog, rootStateCleared, nil
}

func (s *Sorter) runFull(
	ctx context.Context,
	client JMAPClient,
	sourceMailboxID string,
	sourcePath string,
	batchSize int,
	matcher *rules.Matcher,
	folders *folderResolver,
	dryRun bool,
	prog *Progress,
) (string, Progress, bool, error) {
	var startQueryState string
	var prevAnchor string
	var curAnchor string
	var position int
	var usePosition bool

	for {
		if ctx.Err() != nil {
			return "", *prog, false, ctx.Err()
		}

		params := jmap.QueryPageParams{
			ArchiveID:    sourceMailboxID,
			Limit:        batchSize,
			Position:     position,
			Anchor:       curAnchor,
			AnchorOffset: 1,
		}
		if usePosition {
			params.Anchor = ""
		}

		page, err := client.QueryPageAndGet(ctx, params)
		if errors.Is(err, jmap.ErrAnchorNotFound) && !usePosition {
			s.logger.Info("anchor disappeared during full scan; switching to position fallback", "folder", sourcePath)
			usePosition = true
			curAnchor = ""
			continue
		}
		if err != nil {
			return "", *prog, false, err
		}

		if startQueryState == "" {
			startQueryState = page.QueryState
		}
		if len(page.IDs) == 0 {
			break
		}

		movedSet, err := s.processBatch(ctx, client, sourceMailboxID, sourcePath, page.IDs, page.Emails, matcher, folders, dryRun, prog)
		if err != nil {
			return "", *prog, false, err
		}
		s.setProgress(*prog)

		if len(page.IDs) < batchSize {
			break
		}

		if !usePosition {
			lastUnmoved := ""
			for i := len(page.IDs) - 1; i >= 0; i-- {
				id := page.IDs[i]
				if _, moved := movedSet[id]; !moved {
					lastUnmoved = id
					break
				}
			}
			if lastUnmoved != "" {
				prevAnchor = curAnchor
				curAnchor = lastUnmoved
			} else if prevAnchor != "" {
				curAnchor = prevAnchor
			} else {
				curAnchor = ""
				position = 0
			}
		} else {
			position += len(page.IDs) - len(movedSet)
			if position < 0 {
				position = 0
			}
		}

		s.mu.Lock()
		pause := s.cfg.BatchPause
		s.mu.Unlock()
		if pause > 0 {
			if !sleepCtx(ctx, pause) {
				return "", *prog, false, ctx.Err()
			}
		}
	}

	if dryRun {
		return startQueryState, *prog, false, nil
	}

	// Catch-up pass from startQueryState so emails archived during the scan (even older receivedAt) are never missed.
	curState := startQueryState
	stateCleared := false
	for round := 0; round < maxCatchUpRounds; round++ {
		if ctx.Err() != nil {
			return "", *prog, false, ctx.Err()
		}
		latestState, err := client.GetArchiveQueryState(ctx, sourceMailboxID)
		if err != nil {
			return "", *prog, false, err
		}
		if latestState == curState {
			break
		}

		qc, err := client.QueryChanges(ctx, sourceMailboxID, curState, batchSize)
		if errors.Is(err, jmap.ErrCannotCalculateChanges) || errors.Is(err, jmap.ErrTooManyChanges) {
			s.logger.Info("catch-up queryChanges unavailable; next cycle will rescan", "folder", sourcePath, "reason", err.Error())
			stateCleared = true
			break
		}
		if err != nil {
			return "", *prog, false, err
		}

		curState = qc.NewQueryState
		if len(qc.AddedIDs) == 0 {
			break
		}

		for i := 0; i < len(qc.AddedIDs); i += batchSize {
			if ctx.Err() != nil {
				return "", *prog, false, ctx.Err()
			}
			end := min(i+batchSize, len(qc.AddedIDs))
			chunk := qc.AddedIDs[i:end]
			emails, _, err := client.GetEmails(ctx, chunk)
			if err != nil {
				return "", *prog, false, err
			}
			if _, err := s.processBatch(ctx, client, sourceMailboxID, sourcePath, chunk, emails, matcher, folders, false, prog); err != nil {
				return "", *prog, false, err
			}
			s.setProgress(*prog)
		}
	}

	return curState, *prog, stateCleared, nil
}

type plannedMove struct {
	emailID string
	rule    rules.Rule
	from    string
	source  string
	target  string
}

func (s *Sorter) processBatch(
	ctx context.Context,
	client JMAPClient,
	sourceMailboxID string,
	sourcePath string,
	orderedIDs []string,
	emails []jmap.Email,
	matcher *rules.Matcher,
	folders *folderResolver,
	dryRun bool,
	prog *Progress,
) (map[string]struct{}, error) {
	byID := make(map[string]jmap.Email, len(emails))
	for _, em := range emails {
		byID[em.ID] = em
	}

	movedSet := make(map[string]struct{})
	moves := make(map[string]string)
	var plans []plannedMove
	var historyEntries []store.HistoryEntry
	now := time.Now()

	for _, id := range orderedIDs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		em, ok := byID[id]
		if !ok {
			continue
		}
		// Defense in depth: verify message is directly inside the scanned mailbox.
		if !em.MailboxIDs[sourceMailboxID] {
			continue
		}

		prog.Scanned++
		matchedRule, matchedFrom, hit := matcher.Match(em.FromEmails())
		if !hit {
			continue
		}
		prog.Matched++

		// Avoid unnecessary mailbox creation or churn when reorganizing emails already in their target folder.
		if existingTargetID, exists := folders.lookupExisting(matchedRule.Target); exists && existingTargetID == sourceMailboxID {
			prog.SkippedSame++
			continue
		}

		targetID, createdCount, createdEvents, err := folders.resolveOrCreate(ctx, matchedRule.Target, dryRun)
		if err != nil {
			prog.Failed++
			historyEntries = append(historyEntries, store.HistoryEntry{
				Timestamp: now,
				RuleID:    matchedRule.ID,
				RuleName:  matchedRule.Name,
				MatchMode: string(matchedRule.MatchMode),
				Pattern:   matchedRule.Pattern,
				From:      matchedFrom,
				Source:    sourcePath,
				Target:    matchedRule.Target,
				DryRun:    dryRun,
				Result:    "failed",
				Error:     err.Error(),
			})
			continue
		}
		prog.CreatedFolders += createdCount
		for _, targetPath := range createdEvents {
			result := "created_mailbox"
			if dryRun {
				result = "would_create_mailbox"
			}
			historyEntries = append(historyEntries, store.HistoryEntry{
				Timestamp: now,
				RuleID:    matchedRule.ID,
				RuleName:  matchedRule.Name,
				MatchMode: string(matchedRule.MatchMode),
				Pattern:   matchedRule.Pattern,
				From:      matchedFrom,
				Source:    sourcePath,
				Target:    targetPath,
				DryRun:    dryRun,
				Result:    result,
			})
		}

		if targetID == sourceMailboxID {
			prog.SkippedSame++
			continue
		}

		plans = append(plans, plannedMove{
			emailID: id,
			rule:    matchedRule,
			from:    matchedFrom,
			source:  sourcePath,
			target:  matchedRule.Target,
		})
		moves[id] = targetID
	}

	if dryRun {
		for _, p := range plans {
			prog.WouldMove++
			historyEntries = append(historyEntries, store.HistoryEntry{
				Timestamp: now,
				RuleID:    p.rule.ID,
				RuleName:  p.rule.Name,
				MatchMode: string(p.rule.MatchMode),
				Pattern:   p.rule.Pattern,
				From:      p.from,
				Source:    p.source,
				Target:    p.target,
				DryRun:    true,
				Result:    "would_move",
			})
		}
		if err := s.store.AppendHistory(historyEntries); err != nil {
			s.logger.Warn("failed to append history", "err", err)
		}
		return movedSet, nil
	}

	if len(moves) > 0 {
		setRes, err := client.MoveEmails(ctx, sourceMailboxID, moves)
		if err != nil {
			return nil, err
		}
		for _, p := range plans {
			if _, ok := setRes.Updated[p.emailID]; ok {
				movedSet[p.emailID] = struct{}{}
				prog.Moved++
				historyEntries = append(historyEntries, store.HistoryEntry{
					Timestamp: now,
					RuleID:    p.rule.ID,
					RuleName:  p.rule.Name,
					MatchMode: string(p.rule.MatchMode),
					Pattern:   p.rule.Pattern,
					From:      p.from,
					Source:    p.source,
					Target:    p.target,
					DryRun:    false,
					Result:    "moved",
				})
				continue
			}
			if reason, failed := setRes.NotUpdated[p.emailID]; failed {
				prog.Failed++
				historyEntries = append(historyEntries, store.HistoryEntry{
					Timestamp: now,
					RuleID:    p.rule.ID,
					RuleName:  p.rule.Name,
					MatchMode: string(p.rule.MatchMode),
					Pattern:   p.rule.Pattern,
					From:      p.from,
					Source:    p.source,
					Target:    p.target,
					DryRun:    false,
					Result:    "failed",
					Error:     reason,
				})
			}
		}
	}

	if err := s.store.AppendHistory(historyEntries); err != nil {
		s.logger.Warn("failed to append history", "err", err)
	}
	return movedSet, nil
}

type archiveFolder struct {
	id   string
	path string
}

// collectArchiveSubtree returns Archive root plus all descendant mailboxes under it (never outside Archive).
func collectArchiveSubtree(archiveID string, mailboxes []jmap.Mailbox) []archiveFolder {
	children := make(map[string][]jmap.Mailbox)
	for _, mb := range mailboxes {
		if mb.ParentID != "" {
			children[mb.ParentID] = append(children[mb.ParentID], mb)
		}
	}

	var out []archiveFolder
	visited := map[string]struct{}{archiveID: {}}
	var walk func(parentID, parentPath string)
	walk = func(parentID, parentPath string) {
		for _, child := range children[parentID] {
			if _, seen := visited[child.ID]; seen {
				continue
			}
			visited[child.ID] = struct{}{}
			p := parentPath + "/" + child.Name
			out = append(out, archiveFolder{id: child.ID, path: p})
			walk(child.ID, p)
		}
	}

	out = append(out, archiveFolder{id: archiveID, path: "Archive"})
	walk(archiveID, "Archive")
	return out
}

func filterSubtreeScope(subtree []archiveFolder, sourcePath string) ([]archiveFolder, bool, error) {
	sourcePath = strings.TrimSpace(sourcePath)
	if sourcePath == "" || sourcePath == "Archive" {
		return subtree, true, nil
	}
	if _, err := rules.ValidateTarget(sourcePath, nil); err != nil {
		return nil, false, fmt.Errorf("invalid reorganize scope %q: %w", sourcePath, err)
	}
	prefix := sourcePath + "/"
	var scoped []archiveFolder
	for _, f := range subtree {
		if f.path == sourcePath || strings.HasPrefix(f.path, prefix) {
			scoped = append(scoped, f)
		}
	}
	if len(scoped) == 0 {
		return nil, false, fmt.Errorf("reorganize scope %q not found under Archive", sourcePath)
	}
	return scoped, false, nil
}

type folderResolver struct {
	client         JMAPClient
	archiveID      string
	allowedTargets []string
	byKey          map[string]string // parentID + "\x00" + name -> mailboxID
	virtualCreated map[string]struct{}
}

func newFolderResolver(client JMAPClient, archiveID string, mailboxes []jmap.Mailbox, allowedTargets []string) *folderResolver {
	byKey := make(map[string]string, len(mailboxes))
	for _, mb := range mailboxes {
		byKey[folderKey(mb.ParentID, mb.Name)] = mb.ID
	}
	return &folderResolver{
		client:         client,
		archiveID:      archiveID,
		allowedTargets: allowedTargets,
		byKey:          byKey,
		virtualCreated: make(map[string]struct{}),
	}
}

func folderKey(parentID, name string) string {
	return parentID + "\x00" + name
}

func (f *folderResolver) lookupExisting(target string) (string, bool) {
	segs := rules.TargetSegments(target)
	curParent := f.archiveID
	for _, seg := range segs {
		key := folderKey(curParent, seg)
		nextID, ok := f.byKey[key]
		if !ok {
			return "", false
		}
		curParent = nextID
	}
	return curParent, true
}

func (f *folderResolver) resolveOrCreate(ctx context.Context, target string, dryRun bool) (string, int, []string, error) {
	if _, err := rules.ValidateTarget(target, f.allowedTargets); err != nil {
		return "", 0, nil, err
	}
	segs := rules.TargetSegments(target)
	curParent := f.archiveID
	curPath := "Archive"
	created := 0
	var events []string

	for _, seg := range segs {
		curPath += "/" + seg
		key := folderKey(curParent, seg)
		if existingID, ok := f.byKey[key]; ok {
			curParent = existingID
			continue
		}
		if dryRun {
			virtID := "__virtual__:" + curPath
			f.byKey[key] = virtID
			curParent = virtID
			if _, seen := f.virtualCreated[curPath]; !seen {
				f.virtualCreated[curPath] = struct{}{}
				created++
				events = append(events, curPath)
			}
			continue
		}
		mb, err := f.client.CreateMailbox(ctx, curParent, seg)
		if err != nil {
			return "", created, events, fmt.Errorf("create mailbox %q: %w", curPath, err)
		}
		f.byKey[key] = mb.ID
		curParent = mb.ID
		created++
		events = append(events, curPath)
	}
	return curParent, created, events, nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
