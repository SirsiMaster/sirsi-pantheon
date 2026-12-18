package main

import (
	"fmt"
	"log"
	"os"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
)

// superviseLoop runs duty once, then waits for the next tick. After each duty
// it asks whether the installed executable was replaced; if so it returns nil
// (exit 0) so launchd's KeepAlive=true relaunches the supervisor on the new
// image. The check runs only BETWEEN duties, so a replacement that lands during
// a duty never interrupts it. A signal or context end also returns.
func superviseLoop(done <-chan struct{}, doneErr func() error, sig <-chan os.Signal, ticks <-chan time.Time,
	duty func() error, replaced func() bool) error {
	for {
		if err := duty(); err != nil {
			return err
		}
		if replaced() {
			log.Printf("horus supervise: installed executable replaced; exiting 0 for launchd restart on the new image")
			return nil
		}
		select {
		case <-done:
			return doneErr()
		case <-sig:
			fmt.Println("Horus supervisor stopped.")
			return nil
		case <-ticks:
		}
	}
}

// superviseImageCheck reuses the wake loop's identity watch. If the loaded
// image cannot be identified it never reports replacement: Horus stays up.
func superviseImageCheck() func() bool {
	check, err := router.WatchOwnExecutable()
	if err != nil {
		log.Printf("horus supervise: image-replacement check disabled: %v", err)
		return func() bool { return false }
	}
	return check
}
