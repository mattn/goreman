package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

var sleep string

func TestMain(m *testing.M) {
	var dir string
	var err error
	sleep, err = exec.LookPath("sleep")
	if err != nil {
		if runtime.GOOS != "windows" {
			panic(err)
		}

		code := `package main;import ("os";"strconv";"time");func main(){i,_:=strconv.ParseFloat(os.Args[1],64);time.Sleep(time.Duration(i*float64(time.Second)))}`
		dir, err = os.MkdirTemp("", "goreman-test")
		if err != nil {
			panic(err)
		}
		sleep = filepath.Join(dir, "sleep.exe")
		src := filepath.Join(dir, "sleep.go")
		err = os.WriteFile(src, []byte(code), 0644)
		if err != nil {
			panic(err)
		}
		b, err := exec.Command("go", "build", "-o", sleep, src).CombinedOutput()
		if err != nil {
			panic(string(b))
		}
		oldpath := os.Getenv("PATH")
		os.Setenv("PATH", dir+";"+oldpath)
		defer os.Setenv("PATH", oldpath)
	}
	r := m.Run()

	if dir != "" {
		os.RemoveAll(dir)
	}
	os.Exit(r)
}

func startGoreman(ctx context.Context, t *testing.T, ch <-chan os.Signal, file []byte) error {
	t.Helper()
	f, err := os.CreateTemp("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(file); err != nil {
		t.Fatal(err)
	}
	cfg := &config{
		ExitOnError: true,
		Procfile:    f.Name(),
	}
	if ch == nil {
		ch = notifyCh()
	}
	return start(ctx, ch, cfg)
}

func TestGoreman(t *testing.T) {
	var file = []byte(`
web1: sleep 0.1
web2: sleep 0.1
web3: sleep 0.1
web4: sleep 0.1
`)
	if err := startGoreman(context.TODO(), t, nil, file); err != nil {
		t.Fatal(err)
	}
}

func TestGoremanSignal(t *testing.T) {
	var file = []byte(`
web1: sleep 10
web2: sleep 10
web3: sleep 10
web4: sleep 10
`)
	now := time.Now()
	sc := make(chan os.Signal, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		sc <- os.Interrupt
	}()
	if err := startGoreman(context.TODO(), t, sc, file); err != nil {
		t.Fatal(err)
	}
	if dur := time.Since(now); dur > 500*time.Millisecond {
		t.Errorf("test took too much time; should have canceled after about 10ms, got %s", dur)
	}
}

func TestGoremanExitsOnError(t *testing.T) {
	var file = []byte(`
web1: sleep 10
web2: sleep 0.01 && foobarbangbazunknownproc
web3: sleep 10
web4: sleep 10
`)
	now := time.Now()
	// process 2 should exit which should trigger exit of entire program.
	if err := startGoreman(context.TODO(), t, nil, file); err == nil {
		t.Fatal("got nil err, should have received error")
	}
	if dur := time.Since(now); dur > time.Second {
		t.Errorf("test took too much time; should have canceled after 1s, got %s", dur)
	}
}

func TestGoremanExitsOnErrorOtherWay(t *testing.T) {
	var file = []byte(`
web1: sleep 10
web2: sleep 0.01 && exit 2
web3: sleep 10
web4: sleep 10
`)
	// process 2 should exit which should trigger exit of entire program.
	now := time.Now()
	if err := startGoreman(context.TODO(), t, nil, file); err == nil {
		t.Fatal("got nil err, should have received error")
	}
	if dur := time.Since(now); dur > time.Second {
		t.Errorf("test took too much time; should have canceled after 1s, got %s", dur)
	}
}

func TestGoremanStatusRace(t *testing.T) {
	var file = []byte(`
web1: sleep 0.2
`)
	done := make(chan struct{}, 1)
	go func() {
		startGoreman(context.TODO(), t, nil, file)
		done <- struct{}{}
	}()
	gm := &Goreman{}
	for {
		select {
		case <-done:
			return
		default:
			var ret string
			if err := gm.Status(nil, &ret); err != nil {
				t.Error(err)
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func TestPortIncrement(t *testing.T) {
	previousProcs, previousMax, previousIncrement := procs, maxProcNameLength, *portIncrement
	t.Cleanup(func() {
		procs, maxProcNameLength, *portIncrement = previousProcs, previousMax, previousIncrement
	})

	path := filepath.Join(t.TempDir(), "Procfile")
	if err := os.WriteFile(path, []byte("web: web\nworker: worker\n"), 0644); err != nil {
		t.Fatal(err)
	}
	check := func(want uint) {
		t.Helper()
		if err := readProcfile(&config{Procfile: path, BasePort: 5000}); err != nil {
			t.Fatal(err)
		}
		if procs[0].port != 5000 || procs[1].port != want {
			t.Fatalf("got ports %d and %d, want 5000 and %d", procs[0].port, procs[1].port, want)
		}
	}
	check(5100)
	*portIncrement = 2
	check(5002)
}

func TestGoremanReleasesRPCPort(t *testing.T) {
	f, err := os.CreateTemp("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("web1: sleep 0.1\n")); err != nil {
		t.Fatal(err)
	}
	cfg := &config{
		ExitOnError: true,
		Procfile:    f.Name(),
		Port:        18555,
	}
	if err := start(context.TODO(), notifyCh(), cfg); err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("%s:%d", defaultAddr(), cfg.Port)
	for i := 0; i < 100; i++ {
		var ln net.Listener
		ln, err = net.Listen("tcp", addr)
		if err == nil {
			ln.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("RPC port was not released after goreman stopped: %v", err)
}

func TestGoremanRestartAllKeepsSupervisorAlive(t *testing.T) {
	f, err := os.CreateTemp("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("web1: sleep 10\nweb2: sleep 10\n")); err != nil {
		t.Fatal(err)
	}
	cfg := &config{
		Procfile: f.Name(),
		Port:     18556,
	}
	sc := make(chan os.Signal, 1)
	done := make(chan struct{}, 1)
	go func() {
		start(context.TODO(), sc, cfg)
		done <- struct{}{}
	}()
	for i := 0; ; i++ {
		if err = run("restart-all", nil, cfg.Port); err == nil {
			break
		}
		if i > 100 {
			t.Fatalf("could not reach RPC server: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-done:
		t.Fatal("restart-all should not have stopped the supervisor")
	case <-time.After(500 * time.Millisecond):
	}
	sc <- os.Interrupt
	<-done
}

func TestGoremanRestartDoesntLeakGoroutines(t *testing.T) {
	var file = []byte(`
web1: sleep 10
`)
	sc := make(chan os.Signal, 1)
	done := make(chan struct{}, 1)
	go func() {
		startGoreman(context.TODO(), t, sc, file)
		done <- struct{}{}
	}()
	waitRunning := func() {
		for {
			proc := findProc("web1")
			if proc != nil {
				proc.mu.Lock()
				cmd := proc.cmd
				proc.mu.Unlock()
				if cmd != nil && cmd.Process != nil {
					return
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitRunning()
	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		if err := restartProc("web1", nil, nil); err != nil {
			t.Fatal(err)
		}
		waitRunning()
	}
	after := runtime.NumGoroutine()
	t.Logf("goroutines: before=%d after=%d", before, after)
	if after-before > 10 {
		t.Errorf("restarting leaked goroutines: %d before, %d after", before, after)
	}
	sc <- os.Interrupt
	<-done
}

func TestGoremanStopProcDoesntStopOtherProcs(t *testing.T) {
	var file = []byte(`
web1: sleep 10
web2: sleep 10
web3: sleep 10
web4: sleep 10
`)
	goremanStopped := make(chan struct{}, 1)
	sc := make(chan os.Signal, 1)
	go func() {
		startGoreman(context.TODO(), t, sc, file)
		goremanStopped <- struct{}{}
	}()
	for {
		mu.Lock()
		isEmpty := procs == nil
		mu.Unlock()
		if isEmpty {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		proc := findProc("web2")
		if proc == nil {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		proc.mu.Lock()
		cmd := proc.cmd
		proc.mu.Unlock()
		if cmd == nil || cmd.Process == nil {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		// call Sleep that shell will start sleep command
		time.Sleep(time.Second)
		if err := stopProc("web2", nil); err != nil {
			t.Fatal(err)
		}
		break
	}
	select {
	case <-goremanStopped:
		t.Errorf("stopping web2 subprocess should not have stopped supervisor")
	case <-time.After(30 * time.Millisecond):
	}
	sc <- os.Interrupt
}

func TestStartServerIPv6Addr(t *testing.T) {
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback not available: %v", err)
	}
	ln.Close()

	for i, addr := range []string{"::1", "[::1]"} {
		t.Run(addr, func(t *testing.T) {
			t.Setenv("GOREMAN_RPC_ADDR", addr)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			port := uint(18557 + i)
			errCh := make(chan error, 1)
			go func() {
				errCh <- startServer(ctx, make(chan *rpcMessage, 1), port)
			}()

			target := fmt.Sprintf("[::1]:%d", port)
			deadline := time.Now().Add(2 * time.Second)
			for {
				select {
				case err := <-errCh:
					t.Fatalf("startServer returned early: %v", err)
				default:
				}
				conn, err := net.Dial("tcp", target)
				if err == nil {
					conn.Close()
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("RPC server did not accept connections on %s: %v", target, err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
			<-errCh
		})
	}
}
