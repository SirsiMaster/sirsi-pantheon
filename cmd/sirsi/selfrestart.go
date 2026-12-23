package main

import (
	"log"
	"os"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
)

// Long-running commands leave with exit 0 once the installed executable was
// replaced, but only as a launchd job: KeepAlive=true then starts the new one.
const selfRestartEvery = time.Minute

// startedByLaunchd: launchd is the parent and named the job. A process a person
// left running after closing a terminal also has parent 1, but no job name.
func startedByLaunchd(ppid int, service string) bool {
	return ppid == 1 && service != "" && service != "0" && !strings.HasPrefix(service, "application.")
}

func underLaunchd() bool { return startedByLaunchd(os.Getppid(), os.Getenv("XPC_SERVICE_NAME")) }

// selfReplacedCheck never reports a replacement outside launchd, or when the
// running image cannot be identified: the process stays up.
func selfReplacedCheck(launchd bool, watch func() (func() bool, error)) func() bool {
	never := func() bool { return false }
	if !launchd {
		return never
	}
	replaced, err := watch()
	if err != nil {
		log.Printf("image-replacement check disabled: %v", err)
		return never
	}
	return replaced
}

func selfReplaced() func() bool { return selfReplacedCheck(underLaunchd(), router.WatchOwnExecutable) }

// serveUntilStop runs cleanup on a signal, or on a tick that finds the
// executable replaced while nothing is busy.
func serveUntilStop(sig <-chan os.Signal, ticks <-chan time.Time, busy, replaced func() bool, cleanup func()) {
	defer cleanup()
	for {
		select {
		case <-sig:
			return
		case <-ticks:
			if !busy() && replaced() {
				log.Printf("installed executable replaced; exiting 0 for launchd to start the new one")
				return
			}
		}
	}
}

// restartDue asks at most once per selfRestartEvery, and never while holding:
// state the next process could not take over.
func restartDue(holding, replaced func() bool, now func() time.Time) func() bool {
	last := now()
	return func() bool {
		if holding() || now().Sub(last) < selfRestartEvery {
			return false
		}
		last = now()
		return replaced()
	}
}
