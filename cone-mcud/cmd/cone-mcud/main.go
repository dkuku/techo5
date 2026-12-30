package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/kuku/techo5-aether-cone/cone-mcud/internal/dbusapi"
	"github.com/kuku/techo5-aether-cone/cone-mcud/internal/mcu"
)

var Version = "dev"

type txMsg struct {
	msgType byte
	payload []byte
}

func main() {
	os.Exit(run())
}

func run() int {
	uartPath := flag.String("uart", "/dev/ttymxc0", "MCU serial device path")
	cmdlinePath := flag.String("cmdline", "/proc/cmdline", "kernel cmdline path for boot partition confirmation")
	pingInterval := flag.Duration("ping-interval", 5*time.Second, "MCU heartbeat ping interval")
	debug := flag.Bool("debug", false, "enable verbose MCU frame hex logging")
	noConfirm := flag.Bool("no-confirm", false, "do not automatically confirm boot partition to MCU on startup")
	noPowerOff := flag.Bool("no-poweroff", false, "log MCU 0x45 power-off requests without calling /sbin/poweroff")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("cone-mcud", Version)
		return 0
	}
	if *pingInterval <= 0 {
		log.Printf("invalid -ping-interval %v: must be > 0", *pingInterval)
		return 2
	}

	log.SetFlags(log.LstdFlags)
	log.Printf("cone-mcud %s: opening %s", Version, *uartPath)

	uart, err := mcu.OpenUART(*uartPath)
	if err != nil {
		log.Printf("uart open failed: %v", err)
		return 1
	}
	defer uart.Close()

	srv, err := dbusapi.NewServer(uart, *debug)
	if err != nil {
		log.Printf("dbus init failed: %v", err)
		return 1
	}
	defer srv.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Async TX worker so neither the UART reader goroutine nor the main select
	// loop blocks if the MCU momentarily stalls CTS flow control.
	txCh := make(chan txMsg, 16)
	enqueueTx := func(msgType byte, payload []byte) {
		var p []byte
		if len(payload) > 0 {
			p = append([]byte(nil), payload...)
		}
		select {
		case txCh <- txMsg{msgType: msgType, payload: p}:
		default:
			log.Printf("tx queue full, dropping frame 0x%02x", msgType)
		}
	}
	srv.SetAsyncSender(enqueueTx)

	var poweringOff atomic.Bool
	srv.SetPowerOffHandler(func(ev mcu.PowerEvent) {
		if *noPowerOff {
			log.Printf("Skipping /sbin/poweroff (-no-poweroff): timeout=%ds flags=0x%02x", ev.TimeoutSec, ev.Flags)
			return
		}
		if !poweringOff.CompareAndSwap(false, true) {
			return
		}
		log.Printf("Power switch triggered (0x45, timeout=%ds flags=0x%02x): syncing and powering off", ev.TimeoutSec, ev.Flags)
		syscall.Sync()
		cmd := exec.Command("/sbin/poweroff")
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "LD_PRELOAD=") {
				env = append(env, kv)
			}
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			log.Printf("poweroff failed: %v (output=%q)", err, strings.TrimSpace(string(out)))
			time.Sleep(2 * time.Second)
			poweringOff.Store(false)
		}
	})

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-txCh:
				if err := uart.SendFrame(m.msgType, m.payload); err != nil {
					log.Printf("tx frame 0x%02x failed: %v", m.msgType, err)
				}
			}
		}
	}()

	// Start MCU reader goroutine before sending init commands.
	readErrCh := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		var parser mcu.Parser
		for {
			n, err := uart.Read(buf)
			if n > 0 {
				for _, frame := range parser.Feed(buf[:n]) {
					srv.HandleFrame(frame)
				}
			}
			if err != nil {
				select {
				case <-ctx.Done():
					readErrCh <- nil
				default:
					readErrCh <- err
				}
				return
			}
		}
	}()

	// Confirm boot partition to MCU so it does not roll back (unless -no-confirm
	// is set for A/B test partitions where an external watchdog confirms after Wi-Fi).
	if *noConfirm {
		log.Printf("Skipping automatic boot partition confirm (-no-confirm)")
	} else if part, err := mcu.ReadBootPartition(*cmdlinePath); err != nil {
		log.Printf("WARNING: skipping boot partition confirm: %v", err)
	} else {
		confirmed := false
		for attempt := 1; attempt <= 3; attempt++ {
			if err := uart.SendFrame(mcu.MsgSetBootConfig, []byte{part, 0x00}); err != nil {
				log.Printf("confirm boot partition '%c' attempt %d failed: %v", part, attempt, err)
				time.Sleep(500 * time.Millisecond)
				continue
			}
			log.Printf("Confirmed boot partition '%c' to MCU", part)
			confirmed = true
			break
		}
		if !confirmed {
			log.Printf("WARNING: failed to confirm boot partition '%c' after 3 attempts", part)
		}
	}

	var pingSeq atomic.Uint32
	enqueuePing := func() {
		seq := byte(pingSeq.Add(1) - 1)
		if *debug {
			log.Printf("PING seq=0x%02x", seq)
		}
		enqueueTx(mcu.MsgPing, []byte{seq})
	}

	enqueuePing()
	enqueueTx(mcu.MsgGetMCUVersion, nil)
	enqueueTx(mcu.MsgGetSensorState, nil)

	log.Printf("cone-mcud: running")

	ticker := time.NewTicker(*pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("cone-mcud: shutting down")
			return 0
		case err := <-readErrCh:
			if err != nil {
				log.Printf("uart read error: %v", err)
				return 1
			}
			return 0
		case <-ticker.C:
			enqueuePing()
		}
	}
}
