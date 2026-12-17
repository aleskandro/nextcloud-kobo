package pkg

import (
	"bufio"
	"bytes"
	"context"
	"log"
	"os"
	"os/exec"
	"strings"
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
