package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/fsnotify/fsnotify"
)

// RunOptions configures single- or multi-service execution and optional hot-reload supervision.
type RunOptions struct {
	RootDir     string
	Services    []project.ServiceInfo
	Watch       bool
	ExtraArgs   []string
	Env         []string
	Debounce    time.Duration
	GracePeriod time.Duration
	CGOEnabled  string
	GOWORKOff   bool
	Sink        EventSink
}

type serviceSlot struct {
	svc        project.ServiceInfo
	activePath string
	nextPath   string

	mu          sync.Mutex
	proc        *ManagedProcess
	buildCancel context.CancelFunc
	state       ServiceState
	triggerCh   chan struct{}
}

func newServiceSlot(svc project.ServiceInfo) *serviceSlot {
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	active := filepath.Join(svc.Dir, "tmp", "sva-"+svc.Name+ext)
	return &serviceSlot{
		svc:        svc,
		activePath: active,
		nextPath:   active + ".next",
		triggerCh:  make(chan struct{}, 1),
	}
}

func (s *serviceSlot) cancelBuild() {
	s.mu.Lock()
	cancel := s.buildCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *serviceSlot) requestRebuild() {
	s.cancelBuild()
	select {
	case s.triggerCh <- struct{}{}:
	default:
	}
}

func (s *serviceSlot) stopProcess(gracePeriod time.Duration) {
	s.mu.Lock()
	proc := s.proc
	s.proc = nil
	s.state = StateStopped
	s.mu.Unlock()
	if proc != nil {
		proc.Stop(gracePeriod)
	}
}

// Run compiles and supervises one or more Servora services until ctx is canceled (or a service fails in non-watch mode).
func Run(ctx context.Context, opts RunOptions) error {
	if len(opts.Services) == 0 {
		return output.PreconditionError("no runnable services selected")
	}

	absRoot, err := filepath.Abs(opts.RootDir)
	if err != nil {
		return output.InternalError("resolve project root", err)
	}
	if resolved, rErr := filepath.EvalSymlinks(absRoot); rErr == nil {
		absRoot = resolved
	}

	debounce := opts.Debounce
	if debounce <= 0 {
		debounce = 250 * time.Millisecond
	}
	gracePeriod := opts.GracePeriod
	if gracePeriod <= 0 {
		gracePeriod = 5 * time.Second
	}

	slots := make([]*serviceSlot, len(opts.Services))
	for i, svc := range opts.Services {
		slots[i] = newServiceSlot(svc)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	failCh := make(chan error, len(slots))
	var procWatchWG sync.WaitGroup

	shutdownAll := func() {
		cancelRun()
		for _, slot := range slots {
			slot.cancelBuild()
		}
		var stopWG sync.WaitGroup
		for _, slot := range slots {
			stopWG.Add(1)
			go func(sl *serviceSlot) {
				defer stopWG.Done()
				sl.stopProcess(gracePeriod)
				_ = os.Remove(sl.nextPath)
			}(slot)
		}
		stopWG.Wait()
		procWatchWG.Wait()
	}

	if !opts.Watch {
		var initWG sync.WaitGroup
		for _, slot := range slots {
			initWG.Add(1)
			go func(sl *serviceSlot) {
				defer initWG.Done()
				if bErr := buildAndSwap(runCtx, absRoot, sl, opts, gracePeriod, &procWatchWG, failCh); bErr != nil {
					select {
					case failCh <- bErr:
					default:
					}
					cancelRun()
				}
			}(slot)
		}
		initWG.Wait()

		// Return immediately if any initial build or launch failed.
		select {
		case err := <-failCh:
			shutdownAll()
			return err
		default:
		}

		select {
		case <-ctx.Done():
			shutdownAll()
			return nil
		case err := <-failCh:
			shutdownAll()
			return err
		}
	}

	// Watch mode: start recursive fsnotify watcher before initial builds.
	rw, err := newRecursiveWatcher(absRoot)
	if err != nil {
		return err
	}
	defer func() { _ = rw.Close() }()

	depCache := newDepGraphCache(absRoot)
	slotByName := make(map[string]*serviceSlot, len(slots))
	for _, slot := range slots {
		slotByName[slot.svc.Name] = slot
	}

	var workersWG sync.WaitGroup
	for _, slot := range slots {
		workersWG.Add(1)
		go func(sl *serviceSlot) {
			defer workersWG.Done()
			// Initial build & start (isolated: errors are logged without killing sibling services).
			_ = buildAndSwap(runCtx, absRoot, sl, opts, gracePeriod, &procWatchWG, nil)

			for {
				select {
				case <-runCtx.Done():
					return
				case <-sl.triggerCh:
					if runCtx.Err() != nil {
						return
					}
					_ = buildAndSwap(runCtx, absRoot, sl, opts, gracePeriod, &procWatchWG, nil)
				}
			}
		}(slot)
	}

	watchLoop(runCtx, rw, absRoot, debounce, opts.Services, depCache, slotByName)

	shutdownAll()
	workersWG.Wait()
	return nil
}

func watchLoop(
	ctx context.Context,
	rw *recursiveWatcher,
	absRoot string,
	debounce time.Duration,
	services []project.ServiceInfo,
	depCache *depGraphCache,
	slotByName map[string]*serviceSlot,
) {
	pending := make(map[string]struct{})
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()
	timerActive := false

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-rw.watcher.Events:
			if !ok {
				return
			}
			if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) == 0 {
				continue
			}
			evPath := ev.Name
			if resolved, err := filepath.EvalSymlinks(evPath); err == nil {
				evPath = resolved
			}

			if ev.Has(fsnotify.Create) {
				if st, err := os.Stat(evPath); err == nil && st.IsDir() {
					if !shouldIgnoreDir(absRoot, evPath) {
						_ = rw.addTree(evPath)
					}
					continue
				}
			}
			if shouldIgnoreFile(absRoot, evPath) {
				continue
			}
			pending[evPath] = struct{}{}
			if timerActive {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			}
			timer.Reset(debounce)
			timerActive = true

		case <-timer.C:
			timerActive = false
			if len(pending) == 0 {
				continue
			}
			changed := make([]string, 0, len(pending))
			for p := range pending {
				changed = append(changed, p)
			}
			clear(pending)

			affected := depCache.resolveAffected(ctx, services, changed)
			for _, svc := range affected {
				if slot, ok := slotByName[svc.Name]; ok {
					slot.requestRebuild()
				}
			}

		case _, ok := <-rw.watcher.Errors:
			if !ok {
				return
			}
		}
	}
}

func buildAndSwap(
	parentCtx context.Context,
	rootDir string,
	slot *serviceSlot,
	opts RunOptions,
	gracePeriod time.Duration,
	procWatchWG *sync.WaitGroup,
	failCh chan<- error,
) error {
	buildCtx, cancel := context.WithCancel(parentCtx)
	slot.mu.Lock()
	slot.buildCancel = cancel
	slot.state = StateBuilding
	slot.mu.Unlock()

	defer func() {
		cancel()
		slot.mu.Lock()
		slot.buildCancel = nil
		slot.mu.Unlock()
	}()

	emit(opts.Sink, Event{
		Service: slot.svc.Name,
		State:   StateBuilding,
		Stream:  "status",
		Line:    "building...",
	})

	// Build into sidecar .next path so any currently running process stays untouched if compilation fails.
	_, err := CompileService(buildCtx, BuildOptions{
		RootDir:    rootDir,
		Service:    slot.svc,
		OutputPath: slot.nextPath,
		CGOEnabled: opts.CGOEnabled,
		GOWORKOff:  opts.GOWORKOff,
	})
	if err != nil {
		_ = os.Remove(slot.nextPath)
		if buildCtx.Err() != nil {
			// Superseded by a newer file save or overall shutdown; keep existing process undisturbed.
			return nil
		}
		slot.mu.Lock()
		slot.state = StateCompileError
		slot.mu.Unlock()
		emit(opts.Sink, Event{
			Service: slot.svc.Name,
			State:   StateCompileError,
			Stream:  "status",
			Line:    err.Error(),
			Err:     err,
		})
		return err
	}

	if parentCtx.Err() != nil {
		_ = os.Remove(slot.nextPath)
		return nil
	}

	// Stop existing process group cleanly before atomic rename + restart so ports are released.
	slot.stopProcess(gracePeriod)

	if err := os.Rename(slot.nextPath, slot.activePath); err != nil {
		_ = os.Remove(slot.nextPath)
		wrapErr := output.InternalError(fmt.Sprintf("swap binary for %s", slot.svc.Name), err)
		emit(opts.Sink, Event{
			Service: slot.svc.Name,
			State:   StateCompileError,
			Stream:  "status",
			Line:    wrapErr.Error(),
			Err:     wrapErr,
		})
		return wrapErr
	}

	proc, err := StartProcess(slot.activePath, slot.svc, opts.ExtraArgs, opts.Env, opts.Sink)
	if err != nil {
		slot.mu.Lock()
		slot.state = StateExited
		slot.mu.Unlock()
		emit(opts.Sink, Event{
			Service: slot.svc.Name,
			State:   StateExited,
			Stream:  "status",
			Line:    err.Error(),
			Err:     err,
		})
		return err
	}

	slot.mu.Lock()
	slot.proc = proc
	slot.state = StateRunning
	slot.mu.Unlock()

	emit(opts.Sink, Event{
		Service: slot.svc.Name,
		State:   StateRunning,
		Stream:  "status",
		PID:     proc.PID(),
		Line:    fmt.Sprintf("running (pid %d)", proc.PID()),
	})

	procWatchWG.Add(1)
	go func(p *ManagedProcess) {
		defer procWatchWG.Done()
		<-p.Done()
		exitErr := p.Err()

		slot.mu.Lock()
		unexpected := slot.proc == p
		if unexpected {
			slot.proc = nil
			slot.state = StateExited
		}
		slot.mu.Unlock()

		if !unexpected || parentCtx.Err() != nil {
			return
		}

		msg := "process exited"
		if exitErr != nil {
			msg = fmt.Sprintf("exited: %v", exitErr)
		}
		emit(opts.Sink, Event{
			Service: slot.svc.Name,
			State:   StateExited,
			Stream:  "status",
			Line:    msg,
			Err:     exitErr,
		})
		if failCh != nil {
			reportErr := exitErr
			if reportErr == nil {
				reportErr = output.InternalError(fmt.Sprintf("service %q exited unexpectedly", slot.svc.Name), nil)
			}
			select {
			case failCh <- reportErr:
			default:
			}
		}
	}(proc)

	return nil
}

func emit(sink EventSink, ev Event) {
	if sink != nil {
		sink(ev)
	}
}
