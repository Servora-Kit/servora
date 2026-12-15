package runner_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/runner"
	"github.com/stretchr/testify/require"
)

func TestRunWatch_SingleServiceHotReloadAndSyntaxErrorKeepAlive(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	port := pickFreePort(t)
	writeGoMod(t, root, "example.com/singlewatch")
	writeHTTPService(t, filepath.Join(root, "cmd", "server", "main.go"), port, `"v1"`, "")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "internal"), 0o755))

	services, _, err := project.DiscoverServices(root)
	require.NoError(t, err)
	require.Len(t, services, 1)

	rec := newEventRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- runner.Run(ctx, runner.RunOptions{
			RootDir:     root,
			Services:    services,
			Watch:       true,
			Debounce:    60 * time.Millisecond,
			GracePeriod: 2 * time.Second,
			GOWORKOff:   true,
			Sink:        rec.sink,
		})
	}()

	url := fmt.Sprintf("http://127.0.0.1:%d/", port)
	require.Eventually(t, func() bool {
		return fetchBody(url) == "v1"
	}, 20*time.Second, 100*time.Millisecond, "initial server should serve v1")
	pid1 := rec.latestPID(services[0].Name)
	require.Greater(t, pid1, 0)

	// Write a syntax error: compiler must emit CompileError while existing v1 server keeps responding.
	mainPath := filepath.Join(root, "cmd", "server", "main.go")
	require.NoError(t, os.WriteFile(mainPath, []byte("package main\nfunc main( {\n"), 0o644))

	require.Eventually(t, func() bool {
		return rec.countState(services[0].Name, runner.StateCompileError) >= 1
	}, 15*time.Second, 100*time.Millisecond, "syntax error should emit StateCompileError")
	require.Equal(t, "v1", fetchBody(url), "existing live server must keep serving during compile error")
	require.Equal(t, pid1, rec.latestPID(services[0].Name))

	// Fix code to serve v2: atomic .next swap should restart with a new PID serving v2.
	writeHTTPService(t, mainPath, port, `"v2"`, "")
	require.Eventually(t, func() bool {
		return fetchBody(url) == "v2"
	}, 20*time.Second, 100*time.Millisecond, "fixed server should hot-reload and serve v2")
	pid2 := rec.latestPID(services[0].Name)
	require.NotEqual(t, pid1, pid2)

	cancel()
	select {
	case runErr := <-doneCh:
		require.NoError(t, runErr)
	case <-time.After(10 * time.Second):
		t.Fatal("runner.Run did not shut down within timeout")
	}

	requireProcessDead(t, pid2)
}

func TestRunWatch_MultiServiceSharedDepRoutingAndFailureIsolation(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	alphaPort := pickFreePort(t)
	betaPort := pickFreePort(t)

	writeGoMod(t, root, "example.com/microwatch")
	sharedDir := filepath.Join(root, "shared", "greeting")
	require.NoError(t, os.MkdirAll(sharedDir, 0o755))
	sharedFile := filepath.Join(sharedDir, "greeting.go")
	require.NoError(t, os.WriteFile(sharedFile, []byte("package greeting\n\nfunc Value() string { return \"alpha-v1\" }\n"), 0o644))

	alphaMain := filepath.Join(root, "app", "alpha", "service", "cmd", "server", "main.go")
	betaMain := filepath.Join(root, "app", "beta", "service", "cmd", "server", "main.go")
	writeHTTPService(t, alphaMain, alphaPort, `greeting.Value()`, `"example.com/microwatch/shared/greeting"`)
	writeHTTPService(t, betaMain, betaPort, `"beta-v1"`, "")

	services, _, err := project.DiscoverServices(root)
	require.NoError(t, err)
	require.Len(t, services, 2)

	rec := newEventRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- runner.Run(ctx, runner.RunOptions{
			RootDir:     root,
			Services:    services,
			Watch:       true,
			Debounce:    60 * time.Millisecond,
			GracePeriod: 2 * time.Second,
			GOWORKOff:   true,
			Sink:        rec.sink,
		})
	}()

	alphaURL := fmt.Sprintf("http://127.0.0.1:%d/", alphaPort)
	betaURL := fmt.Sprintf("http://127.0.0.1:%d/", betaPort)

	require.Eventually(t, func() bool {
		return fetchBody(alphaURL) == "alpha-v1" && fetchBody(betaURL) == "beta-v1"
	}, 25*time.Second, 100*time.Millisecond, "both services should start and respond")

	alphaPID1 := rec.latestPID("alpha")
	betaPID1 := rec.latestPID("beta")
	betaBuildsBefore := rec.countState("beta", runner.StateBuilding)

	// Edit shared/greeting (imported ONLY by alpha): alpha must hot-reload while beta must NOT rebuild or restart!
	require.NoError(t, os.WriteFile(sharedFile, []byte("package greeting\n\nfunc Value() string { return \"alpha-v2\" }\n"), 0o644))
	require.Eventually(t, func() bool {
		return fetchBody(alphaURL) == "alpha-v2"
	}, 20*time.Second, 100*time.Millisecond, "alpha should reload after shared dependency edit")
	require.NotEqual(t, alphaPID1, rec.latestPID("alpha"))
	require.Equal(t, betaPID1, rec.latestPID("beta"), "beta must keep exact same PID when unaffected shared package changes")
	require.Equal(t, betaBuildsBefore, rec.countState("beta", runner.StateBuilding), "beta must not trigger rebuild")

	// Break alpha with a syntax error: beta must stay completely healthy and unaffected!
	require.NoError(t, os.WriteFile(alphaMain, []byte("package main\nfunc broken( {\n"), 0o644))
	require.Eventually(t, func() bool {
		return rec.countState("alpha", runner.StateCompileError) >= 1
	}, 15*time.Second, 100*time.Millisecond)
	require.Equal(t, "beta-v1", fetchBody(betaURL))
	require.Equal(t, betaPID1, rec.latestPID("beta"))

	alphaPIDFinal := rec.latestPID("alpha")
	cancel()
	select {
	case runErr := <-doneCh:
		require.NoError(t, runErr)
	case <-time.After(10 * time.Second):
		t.Fatal("multi-service runner.Run did not shut down within timeout")
	}

	requireProcessDead(t, alphaPIDFinal)
	requireProcessDead(t, betaPID1)
}

func TestRunOneShot_FailFastStopsSiblingProcessGroup(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	healthyPort := pickFreePort(t)

	writeGoMod(t, root, "example.com/oneshot")
	healthyMain := filepath.Join(root, "app", "healthy", "service", "cmd", "server", "main.go")
	crashMain := filepath.Join(root, "app", "crash", "service", "cmd", "server", "main.go")
	writeHTTPService(t, healthyMain, healthyPort, `"alive"`, "")

	require.NoError(t, os.MkdirAll(filepath.Dir(crashMain), 0o755))
	require.NoError(t, os.WriteFile(crashMain, []byte(`package main

import (
	"os"
	"time"
)

func main() {
	time.Sleep(300 * time.Millisecond)
	os.Exit(1)
}
`), 0o644))

	services, _, err := project.DiscoverServices(root)
	require.NoError(t, err)
	require.Len(t, services, 2)

	rec := newEventRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	runErr := runner.Run(ctx, runner.RunOptions{
		RootDir:     root,
		Services:    services,
		Watch:       false,
		GracePeriod: 2 * time.Second,
		GOWORKOff:   true,
		Sink:        rec.sink,
	})
	require.Error(t, runErr, "non-watch run must return error when a service crashes")

	if healthyPID := rec.latestPID("healthy"); healthyPID > 0 {
		requireProcessDead(t, healthyPID)
	}
}

type eventRecorder struct {
	mu     sync.Mutex
	events []runner.Event
}

func newEventRecorder() *eventRecorder {
	return &eventRecorder{}
}

func (r *eventRecorder) sink(ev runner.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *eventRecorder) latestPID(service string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.events) - 1; i >= 0; i-- {
		if r.events[i].Service == service && r.events[i].PID > 0 {
			return r.events[i].PID
		}
	}
	return 0
}

func (r *eventRecorder) countState(service string, state runner.ServiceState) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, ev := range r.events {
		if ev.Service == service && ev.State == state {
			n++
		}
	}
	return n
}

func pickFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return port
}

func writeGoMod(t *testing.T, root, mod string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte(fmt.Sprintf("module %s\n\ngo 1.27.3\n", mod)), 0o644))
}

func writeHTTPService(t *testing.T, mainPath string, port int, bodyExpr, extraImport string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(mainPath), 0o755))
	impLine := ""
	if extraImport != "" {
		impLine = "\n\t" + extraImport
	}
	src := fmt.Sprintf(`package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"%s
)

var (
	Name    = "test"
	Version = "dev"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, %s)
	})
	srv := &http.Server{Addr: "127.0.0.1:%d", Handler: mux}
	go func() { _ = srv.ListenAndServe() }()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
`, impLine, bodyExpr, port)
	require.NoError(t, os.WriteFile(mainPath, []byte(src), 0o644))
}

func fetchBody(url string) string {
	client := &http.Client{Timeout: 300 * time.Millisecond}
	resp, err := client.Get(url)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return ""
	}
	return string(raw)
}

func requireProcessDead(t *testing.T, pid int) {
	t.Helper()
	require.Eventually(t, func() bool {
		err := syscall.Kill(pid, 0)
		return err != nil
	}, 3*time.Second, 50*time.Millisecond, "process %d should be dead with no orphan remaining", pid)
}
