package pkg

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// startTestBus starts a private D-Bus daemon and returns its address.
func startTestBus(t *testing.T) string {
	t.Helper()

	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	cmd := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("Failed to get dbus-daemon output: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Failed to start dbus-daemon: %v", err)
	}
	t.Cleanup(func() {
		//nolint:errcheck
		cmd.Process.Kill()
		//nolint:errcheck
		cmd.Wait()
	})
	address, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("Failed to read dbus-daemon address: %v", err)
	}
	return strings.TrimSpace(address)
}

func connectTestBus(t *testing.T, address string) *dbus.Conn {
	t.Helper()

	conn, err := dbus.Connect(address)
	if err != nil {
		t.Fatalf("Failed to connect to the test bus: %v", err)
	}
	t.Cleanup(func() {
		//nolint:errcheck
		conn.Close()
	})
	return conn
}

func TestSendToastAndWait(t *testing.T) {
	address := startTestBus(t)
	nickel := connectTestBus(t, address)
	received := make(chan toast, 2)
	mwcToast := func(duration int32, title, message string) *dbus.Error {
		if duration <= 0 || duration > 5000 {
			t.Errorf("Expected a duration accepted by NickelDBus, got %d", duration)
		}
		received <- toast{title: title, message: message}
		return nil
	}
	if err := nickel.ExportMethodTable(map[string]interface{}{"mwcToast": mwcToast},
		nickelDBusPath, nickelDBusInterface); err != nil {
		t.Fatalf("Failed to export the fake NickelDBus: %v", err)
	}
	if _, err := nickel.RequestName(nickelDBusName, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatalf("Failed to register the fake NickelDBus: %v", err)
	}

	n := &NetworkConnectionReconciler{conn: connectTestBus(t, address), toastsChan: make(chan toast, 16)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go n.dispatchMessages(ctx)

	n.sendToastAndWait("title", "message", 10*time.Second)
	// The process may exit as soon as sendToastAndWait returns: the toast must have been received already.
	select {
	case got := <-received:
		if got.title != "title" || got.message != "message" {
			t.Errorf("Unexpected toast: %+v", got)
		}
	default:
		t.Error("Expected the toast to be received before returning")
	}
}

func TestSendToastAndWait_Timeout(t *testing.T) {
	// Nothing reads the queue
	n := &NetworkConnectionReconciler{toastsChan: make(chan toast, 1)}
	for _, name := range []string{"not sent", "queue full"} {
		start := time.Now()
		n.sendToastAndWait(name, "", 50*time.Millisecond)
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("%s: expected to give up after the timeout, took %s", name, elapsed)
		}
	}
}

func TestCheckNickelDBus(t *testing.T) {
	tests := []struct {
		name          string
		registerAfter time.Duration // negative: never registered
		timeout       time.Duration
		expected      bool
		expectedLog   string
	}{
		{"Already available", 0, 10 * time.Second, true, "NickelDBus is available"},
		{"Available later", 100 * time.Millisecond, 10 * time.Second, true, "NickelDBus is available"},
		{"Never available", -1, 200 * time.Millisecond, false, "ERROR: NickelDBus is not available"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			address := startTestBus(t)
			n := &NetworkConnectionReconciler{conn: connectTestBus(t, address)}
			nickel := connectTestBus(t, address)

			var logs bytes.Buffer
			log.SetOutput(&logs)
			defer log.SetOutput(os.Stderr)

			registered := make(chan error, 1)
			register := func() {
				_, err := nickel.RequestName(nickelDBusName, dbus.NameFlagDoNotQueue)
				registered <- err
			}
			switch {
			case tt.registerAfter == 0:
				register()
			case tt.registerAfter > 0:
				time.AfterFunc(tt.registerAfter, register)
			default:
				registered <- nil
			}

			result := n.checkNickelDBus(context.Background(), tt.timeout, 20*time.Millisecond)
			if err := <-registered; err != nil {
				t.Fatalf("Failed to register NickelDBus: %v", err)
			}
			if result != tt.expected {
				t.Errorf("Expected %v, got %v", tt.expected, result)
			}
			if !strings.Contains(logs.String(), tt.expectedLog) {
				t.Errorf("Expected log to contain %q, got %q", tt.expectedLog, logs.String())
			}
		})
	}
}

func TestHandleWmNetworkConnected_ConfigError(t *testing.T) {
	// No config and no D-Bus connection: syncing would panic
	n := &NetworkConnectionReconciler{
		configErr:  errors.New("remotes a and b sync to the same local path /x"),
		toastsChan: make(chan toast, 16),
		wg:         &sync.WaitGroup{},
	}
	n.HandleWmNetworkConnected(context.Background())
	select {
	case got := <-n.toastsChan:
		if got.title != "Nextcloud: invalid configuration" {
			t.Errorf("Unexpected title %q", got.title)
		}
		if !strings.HasPrefix(got.message, "remotes a and b sync to the same local path /x\n") {
			t.Errorf("Expected the message to start with the error, got %q", got.message)
		}
	default:
		t.Fatal("Expected a toast reporting the configuration error")
	}
	if n.syncCtxCancel != nil {
		t.Error("Expected no sync to be started")
	}
}
