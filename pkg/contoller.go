package pkg

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// toast is a short message shown on the screen by Nickel.
type toast struct {
	title   string
	message string
	// sent is optional. If set, it is closed once the toast has been handed to Nickel, or failed to be.
	sent chan struct{}
}

type NetworkConnectionReconciler struct {
	conn          *dbus.Conn
	dbusChan      chan *dbus.Signal
	config        *Config
	toastsChan    chan toast
	wg            *sync.WaitGroup
	syncCtx       context.Context
	syncCtxCancel context.CancelFunc
	// configErr is set if the configuration could not be loaded. The daemon then reports it instead of syncing.
	configErr error
}

const (
	nickelDBusName = "com.github.shermp.nickeldbus"
	nickelDBusPath = "/nickeldbus"
	// NickelDBus uses the same string for its bus name and its interface.
	nickelDBusInterface = nickelDBusName
	// The daemon is started by udev early at boot, usually before Nickel loads NickelDBus. Allow it some time to show
	// up on the bus before reporting it as missing.
	nickelDBusStartupTimeout = 2 * time.Minute
	nickelDBusPollInterval   = 5 * time.Second
	// NickelDBus rejects toasts longer than 5 seconds.
	toastDuration = 5 * time.Second
	// Allow the toasts already in the queue to be shown before giving up on waiting for one.
	toastSendTimeout = 30 * time.Second
)

var networkConnectionFailedErr = fmt.Errorf("network connection failed")

// NewNetworkConnectionReconciler creates the reconciler. If configErr is set, config is ignored: the error is shown
// once NickelDBus is available and at each network connection, instead of syncing. The daemon keeps running, as
// exiting would only make run.sh start it again.
func NewNetworkConnectionReconciler(config *Config, configErr error, ctx context.Context) *NetworkConnectionReconciler {
	conn, err := dbus.SystemBus()
	if err != nil {
		log.Fatalf("Failed to connect to system bus: %v", err)
	}
	ch := make(chan *dbus.Signal, 10)
	call := conn.BusObject().Call("org.freedesktop.DBus.AddMatch", 0,
		"type='signal',interface='"+nickelDBusName+"',member='wmNetworkConnected',path='"+nickelDBusPath+"'")
	if call.Err != nil {
		log.Fatalf("Failed to add D-Bus match: %v", call.Err)
	}
	conn.Signal(ch)
	n := &NetworkConnectionReconciler{
		conn:       conn,
		dbusChan:   ch,
		config:     config,
		configErr:  configErr,
		toastsChan: make(chan toast, 16),
		wg:         &sync.WaitGroup{},
	}
	go n.dispatchMessages(ctx)
	go func() {
		if n.checkNickelDBus(ctx, nickelDBusStartupTimeout, nickelDBusPollInterval) && n.configErr != nil {
			n.reportConfigError()
		}
	}()
	return n
}

// reportConfigError queues a toast showing why the configuration could not be loaded.
func (n *NetworkConnectionReconciler) reportConfigError() {
	n.toastsChan <- toast{
		title:   "Nextcloud: invalid configuration",
		message: n.configErr.Error() + "\nFix config.yaml, then restart the Kobo.",
	}
}

// checkNickelDBus waits for NickelDBus to be available on the system bus and logs an error if it is not within the
// given timeout. Without it, no network connection signal is ever received. The daemon keeps listening in any case, as
// the signals will be received if NickelDBus shows up later. It returns whether NickelDBus was found.
func (n *NetworkConnectionReconciler) checkNickelDBus(ctx context.Context, timeout, interval time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		var available bool
		err := n.conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0,
			nickelDBusName).Store(&available)
		if err == nil && available {
			log.Println("NickelDBus is available")
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			if err != nil {
				log.Println("ERROR: failed to check whether NickelDBus is available:", err)
				return false
			}
			log.Printf("ERROR: NickelDBus is not available after %s. Files will not be synced until it is running. "+
				"Check that it is installed: https://github.com/shermp/NickelDBus\n", timeout)
			return false
		case <-ticker.C:
		}
	}
}

func (n *NetworkConnectionReconciler) Run(ctx context.Context) {
	defer func() {
		fmt.Println("Exiting network connection reconciler")
		n.conn.RemoveSignal(n.dbusChan)
		close(n.dbusChan)
		//nolint:errcheck
		n.conn.Close()
	}()
	for {
		fmt.Println("Listening for network connection signals from Nickel...")
		select {
		case <-ctx.Done():
			fmt.Println("Context done")
			return
		case signal, ok := <-n.dbusChan:
			if !ok {
				log.Println("Signal channel closed")
				return
			}
			if signal == nil {
				log.Println("Received nil signal")
				continue
			}
			fmt.Printf("Received signal: %s\n", signal.Name)
			// Check if the signal is the one we are interested in
			if signal.Name != "com.github.shermp.nickeldbus.wmNetworkConnected" {
				log.Println("Received unexpected signal", signal.Name)
				continue
			}
			n.HandleWmNetworkConnected(ctx)
		}
	}
}

func (n *NetworkConnectionReconciler) HandleWmNetworkConnected(ctx context.Context) {
	if n.configErr != nil {
		log.Println("Not syncing, the configuration is invalid:", n.configErr)
		n.reportConfigError()
		return
	}
	if n.syncCtxCancel != nil {
		n.syncCtxCancel()
	}
	n.wg.Wait()
	n.syncCtx, n.syncCtxCancel = context.WithCancel(ctx)
	n.wg.Add(2)
	go func() {
		defer n.wg.Done()
		n.keepNetworkAlive(n.syncCtx)
	}()
	go func() {
		defer n.wg.Done()
		defer func() {
			if n.syncCtx.Err() == nil {
				n.syncCtxCancel()
				n.syncCtxCancel = nil
			}
		}()
		n.sync(n.syncCtx)
		if n.config.AutoUpdate {
			n.updateNow()
		}
	}()
}

func (n *NetworkConnectionReconciler) keepNetworkAlive(ctx context.Context) {
	ticker := time.NewTicker(time.Second * 30)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Println("[keepNetworkAlive] context closed")
			return
		case <-ticker.C:
			obj := n.conn.Object(nickelDBusName, nickelDBusPath)
			call := obj.Call(nickelDBusInterface+".wfmConnectWirelessSilently", 0)
			if call.Err != nil {
				log.Println("Failed to notify Nickel", call.Err)
			}
		}
	}
}

func (n *NetworkConnectionReconciler) dispatchMessages(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			log.Println("[dispatchMessages] context closed")
			return
		case t := <-n.toastsChan:
			n.notifyNickel(t)
			if t.sent != nil {
				close(t.sent)
			}
			// Leave the toast on the screen before sending the next one
			select {
			case <-ctx.Done():
			case <-time.After(toastDuration):
			}
		}
	}
}

// sendToastAndWait queues a toast and waits for it to be handed to Nickel, or for the timeout to expire. It is meant to
// be used before exiting, as the queued toasts are lost when the process terminates.
func (n *NetworkConnectionReconciler) sendToastAndWait(title, message string, timeout time.Duration) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	t := toast{title: title, message: message, sent: make(chan struct{})}
	select {
	case n.toastsChan <- t:
	case <-deadline.C:
		log.Println("Timed out queuing the toast:", title)
		return
	}
	select {
	case <-t.sent:
	case <-deadline.C:
		log.Println("Timed out waiting for the toast to be sent:", title)
	}
}

func (n *NetworkConnectionReconciler) rescanBooks() {
	obj := n.conn.Object(nickelDBusName, nickelDBusPath)
	call := obj.Call(nickelDBusInterface+".pfmRescanBooks", 0)
	if call.Err != nil {
		log.Println("Failed to rescan books", call.Err)
	}
}

func (n *NetworkConnectionReconciler) notifyNickel(t toast) {
	obj := n.conn.Object(nickelDBusName, nickelDBusPath)
	call := obj.Call(nickelDBusInterface+".mwcToast", 0, int32(toastDuration.Milliseconds()), t.title, t.message)
	if call.Err != nil {
		log.Println("Failed to notify Nickel", call.Err)
	}
}
