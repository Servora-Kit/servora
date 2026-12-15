package runner

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
)

// ServiceState represents the runtime lifecycle state of one supervised service.
type ServiceState string

const (
	StateBuilding     ServiceState = "building"
	StateRunning      ServiceState = "running"
	StateCompileError ServiceState = "compile_error"
	StateExited       ServiceState = "exited"
	StateStopped      ServiceState = "stopped"
)

// Event delivers service lifecycle notifications and child process output lines without coupling to any TUI library.
type Event struct {
	Service string
	State   ServiceState
	Stream  string // "stdout", "stderr", or "status"
	Line    string
	PID     int
	Err     error
}

// EventSink receives synchronized lifecycle and log events from runner.
type EventSink func(Event)

// ManagedProcess owns one directly executed service binary and its isolated process group.
type ManagedProcess struct {
	service string
	cmd     *exec.Cmd
	pid     int

	doneCh  chan struct{}
	exitErr error

	stopOnce sync.Once
}

// StartProcess launches binaryPath inside svc.Dir with its own process group and streams stdout/stderr line-by-line.
func StartProcess(binaryPath string, svc project.ServiceInfo, extraArgs []string, env []string, sink EventSink) (*ManagedProcess, error) {
	args := resolveProcessArgs(svc, extraArgs)
	cmd := exec.Command(binaryPath, args...)
	cmd.Dir = svc.Dir
	if len(env) > 0 {
		cmd.Env = env
	} else {
		cmd.Env = os.Environ()
	}
	configureProcessGroup(cmd)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, output.InternalError(fmt.Sprintf("attach stdout pipe for %s", svc.Name), err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, output.InternalError(fmt.Sprintf("attach stderr pipe for %s", svc.Name), err)
	}

	if err := cmd.Start(); err != nil {
		return nil, output.InternalError(fmt.Sprintf("start service %q", svc.Name), err)
	}

	mp := &ManagedProcess{
		service: svc.Name,
		cmd:     cmd,
		pid:     cmd.Process.Pid,
		doneCh:  make(chan struct{}),
	}

	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go streamPipe(&pipeWG, svc.Name, "stdout", stdoutPipe, sink)
	go streamPipe(&pipeWG, svc.Name, "stderr", stderrPipe, sink)

	go func() {
		pipeWG.Wait()
		mp.exitErr = cmd.Wait()
		close(mp.doneCh)
	}()

	return mp, nil
}

// PID returns the OS process ID (which equals the Unix PGID).
func (p *ManagedProcess) PID() int {
	return p.pid
}

// Done closes after all stdout/stderr pipes drain and the process exits.
func (p *ManagedProcess) Done() <-chan struct{} {
	return p.doneCh
}

// Err returns the process wait error after Done() closes.
func (p *ManagedProcess) Err() error {
	<-p.doneCh
	return p.exitErr
}

// Stop sends SIGTERM to the entire process group, waits up to gracePeriod, then escalates to SIGKILL.
func (p *ManagedProcess) Stop(gracePeriod time.Duration) {
	if gracePeriod <= 0 {
		gracePeriod = 5 * time.Second
	}
	p.stopOnce.Do(func() {
		select {
		case <-p.doneCh:
			return
		default:
		}

		_ = terminateProcessGroup(p.pid)

		timer := time.NewTimer(gracePeriod)
		defer timer.Stop()

		select {
		case <-p.doneCh:
			return
		case <-timer.C:
			_ = killProcessGroup(p.pid)
			<-p.doneCh
		}
	})
}

func resolveProcessArgs(svc project.ServiceInfo, extraArgs []string) []string {
	if len(extraArgs) > 0 {
		return extraArgs
	}
	if project.DirExists(filepath.Join(svc.Dir, "configs")) {
		return []string{"-conf", "./configs"}
	}
	return nil
}

func streamPipe(wg *sync.WaitGroup, svcName, streamName string, r io.Reader, sink EventSink) {
	defer wg.Done()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if sink != nil {
			sink(Event{
				Service: svcName,
				Stream:  streamName,
				Line:    sc.Text(),
			})
		}
	}
}
