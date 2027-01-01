package sorter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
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

type ArchiveFolderInfo struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	IsRoot    bool   `json:"isRoot"`
	Writable  bool   `json:"writable"`
	MayRead   bool   `json:"mayRead"`
	MayCreate bool   `json:"mayCreate"`
}

type Status struct {
	Configured              bool                `json:"configured"`
	MonitoringEnabled       bool                `json:"monitoringEnabled"`
	EnabledRuleCount        int                 `json:"enabledRuleCount"`
	Connected               bool                `json:"connected"`
	EventSourceStatus       string              `json:"eventSourceStatus"`
	ArchiveID               string              `json:"archiveId"`
	ArchiveName             string              `json:"archiveName"`
	ArchiveFolders          []string            `json:"archiveFolders"`
	WritableFolders         []string            `json:"writableFolders"`
	FolderDetails           []ArchiveFolderInfo `json:"folderDetails"`
	MailboxesSynced         bool                `json:"mailboxesSynced"`
	ArchiveSharedRestricted bool                `json:"archiveSharedRestricted"`
	ServicePrincipalID      string              `json:"servicePrincipalId,omitempty"`
	Running                 bool                `json:"running"`
	RunMode                 string              `json:"runMode"`
	RunDryRun               bool                `json:"runDryRun"`
	RunSourcePath           string              `json:"runSourcePath,omitempty"`
	GlobalDryRun            bool                `json:"globalDryRun"`
	NeedsFullScan           bool                `json:"needsFullScan"`
	RulesRevision           int64               `json:"rulesRevision"`
	AllowedTargets          []string            `json:"allowedTargets"`
	ConfiguredBatchSize     int                 `json:"configuredBatchSize"`
	BatchSizeConfigured     bool                `json:"batchSizeConfigured"`
	ServerMaxObjectsInGet   int                 `json:"serverMaxObjectsInGet"`
	ServerMaxObjectsInSet   int                 `json:"serverMaxObjectsInSet"`
	ServerMaxBatch          int                 `json:"serverMaxBatch"`
	EffectiveBatchSize      int                 `json:"effectiveBatchSize"`
	ShowBatchSizeHint       bool                `json:"showBatchSizeHint"`
	Progress                Progress            `json:"progress"`
	LastScanAt              time.Time           `json:"lastScanAt"`
	LastScanDurationMs      int64               `json:"lastScanDurationMs"`
	NextScanAt              time.Time           `json:"nextScanAt"`
	LastError               string              `json:"lastError"`
	LastResult              string              `json:"lastResult"`
}

type triggerReq struct {
	mode       string
	dryRun     bool
	sourcePath string
	recursive  bool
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
	connected               bool
	eventSourceStatus       string
	archiveID               string
	archiveName             string
	archiveFolders          []string
	writableFolders         []string
	folderDetails           []ArchiveFolderInfo
	mailboxesSynced         bool
	archiveSharedRestricted bool
	servicePrincipalID      string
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
	s.writableFolders = nil
	s.folderDetails = nil
	s.mailboxesSynced = false
	s.archiveSharedRestricted = false
	s.servicePrincipalID = ""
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
	return countEnabledActionableRules(list)
}

func countEnabledActionableRules(list []rules.Rule) int {
	n := 0
	for _, r := range list {
		if !r.Enabled {
			continue
		}
		if r.Action == rules.ActionSkip {
			n += countEnabledActionableRules(r.Children)
			continue
		}
		n++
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
	defer func() {
		s.logger.Info("monitoring stopped")
		close(doneCh)
	}()

	s.logger.Info("monitoring started",
		"interval", cfg.ScanInterval.String(),
		"eventSource", cfg.JMAPEventSource && runner != nil,
		"debounce", cfg.EventSourceDebounce.String(),
		"dryRun", cfg.DryRun,
	)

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
						s.logger.Info("eventSource triggered immediate scan")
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
					s.logger.Info("eventSource debounce fired; triggering incremental scan")
					s.Trigger(ModeAuto, cfg.DryRun)
				}
			}
		}()

		go runner(ctx, func(status string) {
			if ctx.Err() != nil {
				return
			}
			s.SetEventSourceStatus(status)
			s.logger.Info("JMAP EventSource status changed", "status", status)
		}, func(newState string) {
			s.logger.Info("JMAP EventSource Email state changed", "newState", newState)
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
	enabledCount := countEnabledActionableRules(list)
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
	writable := make([]string, len(s.writableFolders))
	copy(writable, s.writableFolders)
	details := make([]ArchiveFolderInfo, len(s.folderDetails))
	copy(details, s.folderDetails)

	return Status{
		Configured:              s.client != nil,
		MonitoringEnabled:       s.monitoringEnabled,
		EnabledRuleCount:        enabledCount,
		Connected:               s.connected,
		EventSourceStatus:       s.eventSourceStatus,
		ArchiveID:               s.archiveID,
		ArchiveName:             s.archiveName,
		ArchiveFolders:          folders,
		WritableFolders:         writable,
		FolderDetails:           details,
		MailboxesSynced:         s.mailboxesSynced,
		ArchiveSharedRestricted: s.archiveSharedRestricted,
		ServicePrincipalID:      s.servicePrincipalID,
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
	return s.RunOnceWithOptions(ctx, mode, dryRun, sourcePath, true)
}

// RunOnceWithOptions executes a single scan synchronously with explicit reorganize scope and recursion flag.
func (s *Sorter) RunOnceWithOptions(ctx context.Context, mode string, dryRun bool, sourcePath string, recursive bool) error {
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

	return s.executeScan(scanCtx, mode, dryRun, sourcePath, recursive)
}

// Trigger schedules a scan in the background (coalescing concurrent requests under single-flight semantics).
func (s *Sorter) Trigger(mode string, dryRun bool) bool {
	return s.TriggerWithOptions(mode, dryRun, "", true)
}

// TriggerWithScope schedules a scan with an optional Archive subtree scope for reorganize mode.
func (s *Sorter) TriggerWithScope(mode string, dryRun bool, sourcePath string) bool {
	return s.TriggerWithOptions(mode, dryRun, sourcePath, true)
}

// TriggerWithOptions schedules a scan with explicit reorganize scope and recursion flag.
func (s *Sorter) TriggerWithOptions(mode string, dryRun bool, sourcePath string, recursive bool) bool {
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
	req := triggerReq{mode: mode, dryRun: dryRun, sourcePath: sourcePath, recursive: recursive}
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
		err := s.executeScan(scanCtx, current.mode, current.dryRun, current.sourcePath, current.recursive)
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
		merged.recursive = incoming.recursive
	} else if incoming.mode == ModeReorganize && merged.mode == ModeReorganize {
		if incoming.sourcePath == "" {
			merged.sourcePath = ""
		}
		if incoming.recursive {
			merged.recursive = true
		}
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

func (s *Sorter) MailboxesSynced() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mailboxesSynced
}

func (s *Sorter) WritableFolders() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.writableFolders))
	copy(out, s.writableFolders)
	return out
}

func (s *Sorter) SetKnownMailboxesForTest(writable []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mailboxesSynced = true
	s.writableFolders = append([]string(nil), writable...)
}

// RefreshMailboxes discovers the active JMAP session and updates cached Archive subtree permissions.
func (s *Sorter) RefreshMailboxes(ctx context.Context) error {
	_, _, _, _, err := s.syncSessionAndMailboxes(ctx)
	return err
}

func (s *Sorter) syncSessionAndMailboxes(ctx context.Context) (JMAPClient, jmap.Mailbox, []jmap.Mailbox, []archiveFolder, error) {
	s.mu.Lock()
	client := s.client
	allowedTargets := append([]string(nil), s.cfg.AllowedTargets...)
	s.mu.Unlock()
	if client == nil {
		return nil, jmap.Mailbox{}, nil, nil, ErrNotConfigured
	}

	sess, err := client.Discover(ctx)
	if err != nil {
		return nil, jmap.Mailbox{}, nil, nil, err
	}
	mailboxes, _, err := client.GetMailboxes(ctx)
	if err != nil {
		return nil, jmap.Mailbox{}, nil, nil, err
	}
	archive, err := jmap.FindArchive(mailboxes)
	if err != nil {
		return nil, jmap.Mailbox{}, nil, nil, err
	}

	subtree, details, writable := buildArchiveSubtreeInfo(archive, mailboxes, allowedTargets)
	folderPaths := make([]string, len(subtree))
	for i, f := range subtree {
		folderPaths[i] = f.path
	}

	servicePrincipal := sess.PrimaryMailAccount
	if servicePrincipal == "" {
		for _, a := range sess.Accounts {
			if a.IsPersonal {
				servicePrincipal = a.ID
				break
			}
		}
	}

	s.mu.Lock()
	s.connected = true
	s.updateBatchLimitsLocked(sess)
	s.archiveID = archive.ID
	s.archiveName = archive.Name
	s.archiveFolders = folderPaths
	s.writableFolders = writable
	s.folderDetails = details
	s.mailboxesSynced = true
	s.archiveSharedRestricted = archive.MyRights != nil && !archive.MyRights.MayShare
	s.servicePrincipalID = servicePrincipal
	s.mu.Unlock()

	return client, archive, mailboxes, subtree, nil
}

func (s *Sorter) executeScan(ctx context.Context, mode string, dryRun bool, sourcePath string, recursive bool) error {
	start := time.Now()
	client, archive, mailboxes, subtree, err := s.syncSessionAndMailboxes(ctx)
	if err != nil {
		s.recordError(err, dryRun)
		return err
	}

	s.mu.Lock()
	batchSize := s.effectiveBatch
	allowedTargets := append([]string(nil), s.cfg.AllowedTargets...)
	sharedRestricted := s.archiveSharedRestricted
	s.mu.Unlock()

	folders := newFolderResolver(client, archive.ID, mailboxes, allowedTargets, sharedRestricted)

	startRulesRev, ruleList, groupOrder := s.store.GetRuleSet()
	matcher := rules.NewGroupedMatcher(ruleList, groupOrder)
	st := s.store.GetState()

	var finalQueryState string
	var stateCleared bool
	var updateRootState bool
	var prog Progress

	if mode == ModeReorganize {
		scoped, includesRoot, scopeErr := filterSubtreeScope(subtree, sourcePath, recursive)
		if scopeErr != nil {
			s.recordError(scopeErr, dryRun)
			return scopeErr
		}
		s.logger.Info("scan started", "mode", mode, "scope", sourcePath, "recursive", recursive, "folders", len(scoped), "dryRun", dryRun, "rulesRev", startRulesRev, "batchSize", batchSize)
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
			s.logger.Info("scan started",
				"mode", mode,
				"strategy", "incremental",
				"dryRun", dryRun,
				"rulesRev", startRulesRev,
				"sinceState", st.QueryState,
				"archiveTotal", archive.TotalEmails,
				"lastArchiveTotal", st.LastArchiveTotal,
				"batchSize", batchSize,
			)
			var fellBack bool
			finalQueryState, prog, fellBack, err = s.runIncremental(ctx, client, archive.ID, "Archive", st.QueryState, archive.TotalEmails, st.LastArchiveTotal, st.LastArchiveTotalKnown, batchSize, matcher, folders, dryRun)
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
			s.logger.Info("scan started", "mode", mode, "strategy", "full", "dryRun", dryRun, "rulesRev", startRulesRev, "batchSize", batchSize)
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

	s.logger.Info("scan finished",
		"mode", mode,
		"dryRun", dryRun,
		"scanned", prog.Scanned,
		"matched", prog.Matched,
		"moved", prog.Moved,
		"wouldMove", prog.WouldMove,
		"skippedSame", prog.SkippedSame,
		"createdFolders", prog.CreatedFolders,
		"failed", prog.Failed,
		"durationMs", durationMs,
		"queryState", finalQueryState,
		"stateCleared", stateCleared,
	)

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
			remaining := archive.TotalEmails - prog.Moved
			if remaining < 0 {
				remaining = 0
			}
			newState.LastArchiveTotal = remaining
			newState.LastArchiveTotalKnown = true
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
	archiveTotal int,
	lastArchiveTotal int,
	lastArchiveTotalKnown bool,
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
		if lastArchiveTotalKnown && archiveTotal > lastArchiveTotal {
			s.logger.Info("archive totalEmails increased while queryState unchanged; falling back to full scan",
				"folder", sourcePath,
				"queryState", sinceState,
				"lastArchiveTotal", lastArchiveTotal,
				"archiveTotal", archiveTotal,
			)
			return "", prog, true, nil
		}
		s.logger.Info("incremental scan skipped (state unchanged)", "folder", sourcePath, "queryState", sinceState)
		return sinceState, prog, false, nil
	}

	// Pass maxChanges=0 so Stalwart uses its full server limit instead of failing prematurely at batchSize.
	qc, err := client.QueryChanges(ctx, archiveID, sinceState, 0)
	if errors.Is(err, jmap.ErrCannotCalculateChanges) || errors.Is(err, jmap.ErrTooManyChanges) {
		s.logger.Info("queryChanges unavailable; falling back to full scan",
			"folder", sourcePath,
			"sinceState", sinceState,
			"latestState", latestState,
			"reason", err.Error(),
		)
		return "", prog, true, nil
	}
	if err != nil {
		return "", prog, false, err
	}

	s.logger.Info("incremental queryChanges result",
		"folder", sourcePath,
		"oldState", qc.OldQueryState,
		"newState", qc.NewQueryState,
		"added", len(qc.AddedIDs),
		"removed", len(qc.RemovedIDs),
		"lastArchiveTotal", lastArchiveTotal,
		"archiveTotal", archiveTotal,
	)

	// Workaround for Stalwart Email/queryChanges bug where newly moved-in emails may appear in `removed` with empty `added`.
	candidateIDs := append([]string(nil), qc.AddedIDs...)
	if len(qc.AddedIDs) == 0 && len(qc.RemovedIDs) > 0 && (!lastArchiveTotalKnown || archiveTotal >= lastArchiveTotal) {
		s.logger.Info("queryChanges returned removed IDs with empty added; probing removed IDs in Archive root",
			"folder", sourcePath,
			"count", len(qc.RemovedIDs),
			"lastArchiveTotal", lastArchiveTotal,
			"archiveTotal", archiveTotal,
		)
		candidateIDs = append(candidateIDs, qc.RemovedIDs...)
	}

	if len(candidateIDs) > 0 {
		for i := 0; i < len(candidateIDs); i += batchSize {
			if ctx.Err() != nil {
				return "", prog, false, ctx.Err()
			}
			end := min(i+batchSize, len(candidateIDs))
			chunk := candidateIDs[i:end]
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

	// Only fall back to full scan if Archive gained emails and neither added nor removed probes saw them.
	if len(qc.AddedIDs) == 0 && prog.Scanned == 0 && lastArchiveTotalKnown && archiveTotal > lastArchiveTotal {
		s.logger.Info("queryChanges reported no reachable additions but archive totalEmails increased; falling back to full scan",
			"folder", sourcePath,
			"oldState", qc.OldQueryState,
			"newState", qc.NewQueryState,
			"lastArchiveTotal", lastArchiveTotal,
			"archiveTotal", archiveTotal,
		)
		return "", prog, true, nil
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

	batchNum := 0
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

		batchNum++
		movedSet, err := s.processBatch(ctx, client, sourceMailboxID, sourcePath, page.IDs, page.Emails, matcher, folders, dryRun, prog)
		if err != nil {
			return "", *prog, false, err
		}
		s.setProgress(*prog)
		s.logger.Info("full scan batch completed",
			"folder", sourcePath,
			"batch", batchNum,
			"fetched", len(page.IDs),
			"movedInBatch", len(movedSet),
			"totalScanned", prog.Scanned,
			"totalMoved", prog.Moved,
			"totalFailed", prog.Failed,
		)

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

		// Pass maxChanges=0 so Stalwart uses its full server limit instead of failing prematurely at batchSize.
		qc, err := client.QueryChanges(ctx, sourceMailboxID, curState, 0)
		if errors.Is(err, jmap.ErrCannotCalculateChanges) || errors.Is(err, jmap.ErrTooManyChanges) {
			s.logger.Info("catch-up queryChanges unavailable; next cycle will rescan",
				"folder", sourcePath,
				"round", round+1,
				"sinceState", curState,
				"latestState", latestState,
				"reason", err.Error(),
			)
			stateCleared = true
			break
		}
		if err != nil {
			return "", *prog, false, err
		}

		s.logger.Info("catch-up queryChanges result",
			"folder", sourcePath,
			"round", round+1,
			"oldState", qc.OldQueryState,
			"newState", qc.NewQueryState,
			"added", len(qc.AddedIDs),
			"removed", len(qc.RemovedIDs),
		)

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
	emailID      string
	rule         rules.Rule
	field        string
	from         string
	matchedValue string
	subject      string
	source       string
	target       string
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

	s.mu.Lock()
	includeSubject := s.cfg.HistoryIncludeSubject
	s.mu.Unlock()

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
		fromList := em.FromEmails()
		matchRes, hit := matcher.MatchEmail(rules.EmailMeta{
			From:    fromList,
			To:      em.ToEmails(),
			Subject: em.Subject,
		})
		if !hit {
			continue
		}
		prog.Matched++

		matchedRule := matchRes.Rule
		targetPath := matchRes.Target
		displayFrom := ""
		if len(fromList) > 0 {
			displayFrom = fromList[0]
		}
		matchedVal := ""
		if matchRes.MatchedField == rules.FieldFrom {
			displayFrom = matchRes.MatchedValue
		} else if matchRes.MatchedField == rules.FieldTo {
			matchedVal = matchRes.MatchedValue
		}
		historySubject := ""
		if includeSubject && em.Subject != "" {
			historySubject = rules.SanitizeSubjectForHistory(em.Subject, rules.DefaultMaxHistorySubjectRunes)
		}

		// Avoid unnecessary mailbox creation or churn when emails are already in their target folder (including Archive root).
		if existingTargetID, exists := folders.lookupExisting(targetPath); exists && existingTargetID == sourceMailboxID {
			prog.SkippedSame++
			continue
		}

		targetID, createdCount, createdEvents, err := folders.resolveOrCreate(ctx, targetPath, dryRun)
		if err != nil {
			prog.Failed++
			historyEntries = append(historyEntries, store.HistoryEntry{
				Timestamp:    now,
				RuleID:       matchedRule.ID,
				RuleName:     matchedRule.Name,
				Field:        string(matchRes.MatchedField),
				MatchMode:    string(matchedRule.MatchMode),
				Negate:       matchedRule.Negate,
				Pattern:      matchedRule.Pattern,
				From:         displayFrom,
				MatchedValue: matchedVal,
				Subject:      historySubject,
				Source:       sourcePath,
				Target:       targetPath,
				DryRun:       dryRun,
				Result:       "failed",
				Error:        err.Error(),
			})
			continue
		}
		prog.CreatedFolders += createdCount
		for _, createdPath := range createdEvents {
			result := "created_mailbox"
			if dryRun {
				result = "would_create_mailbox"
			}
			historyEntries = append(historyEntries, store.HistoryEntry{
				Timestamp:    now,
				RuleID:       matchedRule.ID,
				RuleName:     matchedRule.Name,
				Field:        string(matchRes.MatchedField),
				MatchMode:    string(matchedRule.MatchMode),
				Negate:       matchedRule.Negate,
				Pattern:      matchedRule.Pattern,
				From:         displayFrom,
				MatchedValue: matchedVal,
				Subject:      historySubject,
				Source:       sourcePath,
				Target:       createdPath,
				DryRun:       dryRun,
				Result:       result,
			})
		}

		if targetID == sourceMailboxID {
			prog.SkippedSame++
			continue
		}

		plans = append(plans, plannedMove{
			emailID:      id,
			rule:         matchedRule,
			field:        string(matchRes.MatchedField),
			from:         displayFrom,
			matchedValue: matchedVal,
			subject:      historySubject,
			source:       sourcePath,
			target:       targetPath,
		})
		moves[id] = targetID
	}

	if dryRun {
		for _, p := range plans {
			prog.WouldMove++
			historyEntries = append(historyEntries, store.HistoryEntry{
				Timestamp:    now,
				RuleID:       p.rule.ID,
				RuleName:     p.rule.Name,
				Field:        p.field,
				MatchMode:    string(p.rule.MatchMode),
				Negate:       p.rule.Negate,
				Pattern:      p.rule.Pattern,
				From:         p.from,
				MatchedValue: p.matchedValue,
				Subject:      p.subject,
				Source:       p.source,
				Target:       p.target,
				DryRun:       true,
				Result:       "would_move",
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
					Timestamp:    now,
					RuleID:       p.rule.ID,
					RuleName:     p.rule.Name,
					Field:        p.field,
					MatchMode:    string(p.rule.MatchMode),
					Negate:       p.rule.Negate,
					Pattern:      p.rule.Pattern,
					From:         p.from,
					MatchedValue: p.matchedValue,
					Subject:      p.subject,
					Source:       p.source,
					Target:       p.target,
					DryRun:       false,
					Result:       "moved",
				})
				continue
			}
			if reason, failed := setRes.NotUpdated[p.emailID]; failed {
				prog.Failed++
				historyEntries = append(historyEntries, store.HistoryEntry{
					Timestamp:    now,
					RuleID:       p.rule.ID,
					RuleName:     p.rule.Name,
					Field:        p.field,
					MatchMode:    string(p.rule.MatchMode),
					Negate:       p.rule.Negate,
					Pattern:      p.rule.Pattern,
					From:         p.from,
					MatchedValue: p.matchedValue,
					Subject:      p.subject,
					Source:       p.source,
					Target:       p.target,
					DryRun:       false,
					Result:       "failed",
					Error:        reason,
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

// buildArchiveSubtreeInfo returns Archive root plus all descendant mailboxes and computes writable target folders.
func buildArchiveSubtreeInfo(archive jmap.Mailbox, mailboxes []jmap.Mailbox, allowedTargets []string) ([]archiveFolder, []ArchiveFolderInfo, []string) {
	children := make(map[string][]jmap.Mailbox)
	for _, mb := range mailboxes {
		if mb.ParentID != "" {
			children[mb.ParentID] = append(children[mb.ParentID], mb)
		}
	}

	var out []archiveFolder
	var details []ArchiveFolderInfo
	var writable []string
	visited := map[string]struct{}{archive.ID: {}}

	rootMayRead := archive.MyRights == nil || archive.MyRights.MayReadItems
	rootMayAdd := archive.MyRights == nil || archive.MyRights.MayAddItems
	rootMayCreate := archive.MyRights == nil || archive.MyRights.MayCreateChild

	out = append(out, archiveFolder{id: archive.ID, path: "Archive"})
	details = append(details, ArchiveFolderInfo{
		ID:        archive.ID,
		Path:      "Archive",
		IsRoot:    true,
		Writable:  rootMayAdd,
		MayRead:   rootMayRead,
		MayCreate: rootMayCreate,
	})

	var walk func(parentID, parentPath string)
	walk = func(parentID, parentPath string) {
		kids := append([]jmap.Mailbox(nil), children[parentID]...)
		sort.Slice(kids, func(i, j int) bool { return kids[i].Name < kids[j].Name })
		for _, child := range kids {
			if _, seen := visited[child.ID]; seen {
				continue
			}
			visited[child.ID] = struct{}{}
			p := parentPath + "/" + child.Name
			mayRead := child.MyRights == nil || child.MyRights.MayReadItems
			mayAdd := child.MyRights == nil || child.MyRights.MayAddItems
			mayCreate := child.MyRights == nil || child.MyRights.MayCreateChild
			rel := strings.TrimPrefix(p, rules.ArchivePrefix)
			allowed := len(allowedTargets) == 0 || slices.Contains(allowedTargets, rel)
			isWritable := mayAdd && allowed

			out = append(out, archiveFolder{id: child.ID, path: p})
			details = append(details, ArchiveFolderInfo{
				ID:        child.ID,
				Path:      p,
				IsRoot:    false,
				Writable:  isWritable,
				MayRead:   mayRead,
				MayCreate: mayCreate,
			})
			if isWritable {
				writable = append(writable, p)
			}
			walk(child.ID, p)
		}
	}

	walk(archive.ID, "Archive")
	return out, details, writable
}

func filterSubtreeScope(subtree []archiveFolder, sourcePath string, recursive bool) ([]archiveFolder, bool, error) {
	sourcePath = strings.TrimSpace(sourcePath)
	if sourcePath == "" || sourcePath == "Archive" {
		if recursive {
			return subtree, true, nil
		}
		for _, f := range subtree {
			if f.path == "Archive" {
				return []archiveFolder{f}, true, nil
			}
		}
		return nil, false, errors.New("Archive root not found")
	}
	if _, err := rules.ValidateTarget(sourcePath, nil); err != nil {
		return nil, false, fmt.Errorf("invalid reorganize scope %q: %w", sourcePath, err)
	}
	prefix := sourcePath + "/"
	var scoped []archiveFolder
	for _, f := range subtree {
		if f.path == sourcePath || (recursive && strings.HasPrefix(f.path, prefix)) {
			scoped = append(scoped, f)
		}
	}
	if len(scoped) == 0 {
		return nil, false, fmt.Errorf("reorganize scope %q not found under Archive", sourcePath)
	}
	return scoped, false, nil
}

type folderResolver struct {
	client           JMAPClient
	archiveID        string
	allowedTargets   []string
	sharedRestricted bool
	byKey            map[string]jmap.Mailbox // parentID + "\x00" + name -> mailbox
	virtualCreated   map[string]struct{}
}

func newFolderResolver(client JMAPClient, archiveID string, mailboxes []jmap.Mailbox, allowedTargets []string, sharedRestricted bool) *folderResolver {
	byKey := make(map[string]jmap.Mailbox, len(mailboxes))
	for _, mb := range mailboxes {
		byKey[folderKey(mb.ParentID, mb.Name)] = mb
	}
	return &folderResolver{
		client:           client,
		archiveID:        archiveID,
		allowedTargets:   allowedTargets,
		sharedRestricted: sharedRestricted,
		byKey:            byKey,
		virtualCreated:   make(map[string]struct{}),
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
		mb, ok := f.byKey[key]
		if !ok {
			return "", false
		}
		curParent = mb.ID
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

	for i, seg := range segs {
		curPath += "/" + seg
		isLeaf := i == len(segs)-1
		key := folderKey(curParent, seg)
		if existing, ok := f.byKey[key]; ok {
			if isLeaf && existing.MyRights != nil && !existing.MyRights.MayAddItems {
				return "", created, events, fmt.Errorf("目标文件夹 %s (ID: %s) 缺少 mayAddItems 写入权限，请先补全共享权限", curPath, existing.ID)
			}
			curParent = existing.ID
			continue
		}
		if f.sharedRestricted {
			return "", created, events, fmt.Errorf("目标文件夹 %s 尚未创建或未共享写入权限，请在页面「新建并共享目录」中创建", curPath)
		}
		if dryRun {
			virtID := "__virtual__:" + curPath
			f.byKey[key] = jmap.Mailbox{ID: virtID, Name: seg, ParentID: curParent}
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
		f.byKey[key] = mb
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

// SampledEmail holds lightweight metadata sampled for rule suggestions.
type SampledEmail struct {
	ID         string
	MailboxID  string
	SourcePath string
	From       []string
	To         []string
	Subject    string
}

// SampleEmails fetches metadata (from, to, subject, mailboxIds) from a strictly scoped Archive path.
// It never touches INBOX or any folder outside Archive, and never fetches body/HTML/attachments.
func (s *Sorter) SampleEmails(ctx context.Context, sourcePath string, recursive bool, maxEmails int) ([]SampledEmail, bool, error) {
	s.mu.Lock()
	client := s.client
	batchSize := s.effectiveBatch
	allowedTargets := append([]string(nil), s.cfg.AllowedTargets...)
	s.mu.Unlock()

	if client == nil {
		return nil, false, ErrNotConfigured
	}
	if batchSize <= 0 {
		batchSize = 200
	}

	mailboxes, _, err := client.GetMailboxes(ctx)
	if err != nil {
		return nil, false, err
	}
	archive, err := jmap.FindArchive(mailboxes)
	if err != nil {
		return nil, false, err
	}
	subtree, _, _ := buildArchiveSubtreeInfo(archive, mailboxes, allowedTargets)
	scoped, _, err := filterSubtreeScope(subtree, sourcePath, recursive)
	if err != nil {
		return nil, false, err
	}

	var out []SampledEmail
	truncated := false
	for _, folder := range scoped {
		position := 0
		for {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			limit := batchSize
			if maxEmails > 0 {
				remaining := maxEmails - len(out)
				if remaining <= 0 {
					truncated = true
					return out, truncated, nil
				}
				if limit > remaining {
					limit = remaining
				}
			}
			page, err := client.QueryPageAndGet(ctx, jmap.QueryPageParams{
				ArchiveID: folder.id,
				Limit:     limit,
				Position:  position,
			})
			if err != nil {
				return nil, false, err
			}
			if len(page.IDs) == 0 {
				break
			}
			byID := make(map[string]jmap.Email, len(page.Emails))
			for _, em := range page.Emails {
				byID[em.ID] = em
			}
			for _, id := range page.IDs {
				em, ok := byID[id]
				if !ok || !em.MailboxIDs[folder.id] {
					continue
				}
				out = append(out, SampledEmail{
					ID:         em.ID,
					MailboxID:  folder.id,
					SourcePath: folder.path,
					From:       em.FromEmails(),
					To:         em.ToEmails(),
					Subject:    em.Subject,
				})
				if maxEmails > 0 && len(out) >= maxEmails {
					// Check if there are likely more emails on this page or subsequent pages.
					if len(page.IDs) >= limit {
						truncated = true
					}
					return out, truncated, nil
				}
			}
			if len(page.IDs) < limit {
				break
			}
			position += len(page.IDs)
		}
	}
	return out, truncated, nil
}
