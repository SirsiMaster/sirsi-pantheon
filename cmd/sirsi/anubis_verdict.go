package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/cleaner"
	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
	"github.com/SirsiMaster/sirsi-pantheon/internal/verdict"
)

// `sirsi anubis verdict` — go/no-go judgment that learns the environment's
// authorized cleanup patterns (ADR-121). It decides and records; it never
// deletes. A tool-wide cleaner needs separate scope verification and authority.
var (
	verdictSensitive  bool
	verdictGo         bool
	verdictNoGo       bool
	verdictNever      bool
	verdictBy         string
	verdictOwner      string
	verdictGeneralize bool
	verdictOwnerRef   string
	verdictTop        int
)

var anubisVerdictCmd = &cobra.Command{
	Use:   "verdict",
	Short: "Go/no-go judgment that learns which cleanups this environment authorizes",
	Long: `Weigh paths for cleanup and learn from every answer.

Each path first meets a fixed floor nothing can override: protected system
paths, your personal folders (Desktop, Documents, Downloads, Pictures, Music,
Movies, iCloud Drive, Mail, Messages, Trash), the never list, observed recent
modification times, git-tracked files, and visible open files. The bounded
modification scan refuses when it reports an incomplete traversal; neither it
nor unprivileged lsof proves the absence of all writes or other users' open
files. Past the floor, Anubis uses what it has learned: verdicts recorded by
the owner (weight 10) and by the
owning lanes or apps (weight 1) on the same path pattern. A pattern is
authorized at 0.90 confidence (0.98 with --sensitive); one later no-go stops it.

A go verdict is not proof that a later cleanup is safe. Tool-wide cleaners
may affect other paths and require separate scope verification and authority.
Nothing here deletes anything. Learned data stays on this machine.`,
}

var verdictWeighCmd = &cobra.Command{
	Use:   "weigh <path>...",
	Short: "Judge paths: go, nogo, ask (needs an owner answer) or defer (tool busy)",
	Args:  cobra.MinimumNArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		store, probe, err := openVerdict()
		if err != nil {
			return err
		}
		out := make([]verdict.Verdict, 0, len(args))
		for _, a := range args {
			out = append(out, verdict.Weigh(a, store, probe, verdictSensitive))
		}
		if JsonOutput {
			return emitJSON(out)
		}
		for _, v := range out {
			fmt.Printf("𓁢 %-5s %s\n      %s", v.Action, v.Path, v.Reason)
			if v.Pattern != "" {
				fmt.Printf(" [confidence %.2f of %.2f]", v.Confidence, v.Threshold)
			}
			if v.Advisory != "" {
				fmt.Printf("\n      advisory: %s", v.Advisory)
			}
			fmt.Println()
		}
		return nil
	},
}

var verdictRecordCmd = &cobra.Command{
	Use:   "record <path>",
	Short: "Teach Anubis a verdict: --go or --nogo (or --never), and who gave it (--by)",
	Args:  cobra.ExactArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		picked := 0
		for _, b := range []bool{verdictGo, verdictNoGo, verdictNever} {
			if b {
				picked++
			}
		}
		if picked != 1 {
			return fmt.Errorf("pass exactly one of --go, --nogo or --never")
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		abs, err := filepath.Abs(args[0])
		if err != nil {
			return err
		}
		norm := verdict.Normalize(abs, home)
		storePath := verdict.DefaultStorePath(home)
		if verdictBy == "owner" && verdictOwnerRef != "" {
			// The owner's word needs a router item from the owner that names the path.
			self, err := os.Executable() // this binary, never whichever sirsi is first on PATH
			if err != nil {
				return err
			}
			show := func(ref string) (string, error) {
				out, err := exec.Command(self, "router", "show", ref).Output()
				return string(out), err
			}
			if err := verdict.CheckOwnerRef(show, verdictOwnerRef, abs, norm); err != nil {
				return err
			}
		}
		if verdictNever {
			if err := verdict.Mutate(storePath, func(s *verdict.Store) error { s.AddNever(norm); return nil }); err != nil {
				return err
			}
			fmt.Printf("𓁢 %s is on the never list\n", norm)
			return nil
		}
		action := verdict.Go
		if verdictNoGo {
			action = verdict.NoGo
		}
		var p verdict.Pattern
		err = verdict.Mutate(storePath, func(s *verdict.Store) error {
			var e error
			p, e = s.Record(norm, action, verdictBy, verdictOwner, verdictOwnerRef, verdictGeneralize, time.Now())
			return e
		})
		if err != nil {
			return err
		}
		if JsonOutput {
			return emitJSON(p)
		}
		fmt.Printf("𓁢 learned %s on %s (by %s); confidence now %.2f\n", action, p.Glob, verdictBy, p.Confidence())
		return nil
	},
}

var verdictPatternsCmd = &cobra.Command{
	Use:   "patterns",
	Short: "List the learned patterns and the never list",
	RunE: func(_ *cobra.Command, _ []string) error {
		store, _, err := openVerdict()
		if err != nil {
			return err
		}
		if JsonOutput {
			return emitJSON(store)
		}
		if len(store.Patterns) == 0 && len(store.Never) == 0 {
			fmt.Println("𓁢 nothing learned yet — record verdicts with `sirsi anubis verdict record`")
			return nil
		}
		for _, p := range store.Patterns {
			fmt.Printf("𓁢 %-5s %.2f  %s  owner=%s  last by %s %s\n", p.LastAction, p.Confidence(),
				p.Glob, p.Owner, p.LastBy, p.Updated.Format("2006-01-02"))
		}
		for _, n := range store.Never {
			fmt.Printf("𓁢 never  %s\n", n)
		}
		return nil
	},
}

var verdictLearnCmd = &cobra.Command{
	Use:   "learn",
	Short: "Measure this machine's home folders and show what grew since the last run",
	RunE: func(_ *cobra.Command, _ []string) error {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dir := verdict.SnapshotDir(home)
		prev, err := verdict.LatestSnapshot(dir)
		if err != nil {
			return err
		}
		cur, err := verdict.TakeSnapshot(home, cleaner.DirSize, time.Now())
		if err != nil {
			return err
		}
		if err := verdict.SaveSnapshot(dir, cur); err != nil {
			return err
		}
		base := verdict.Snapshot{}
		if prev != nil {
			base = *prev
		}
		changes := verdict.Growth(base, cur)
		if verdictTop > 0 && len(changes) > verdictTop {
			changes = changes[:verdictTop]
		}
		if JsonOutput {
			return emitJSON(changes)
		}
		if prev == nil {
			fmt.Println("𓁢 first measurement saved; largest folders:")
		} else {
			fmt.Printf("𓁢 growth since %s:\n", prev.Taken.Local().Format("2006-01-02 15:04"))
		}
		for _, c := range changes {
			sign, d := "+", c.Delta
			if d < 0 {
				sign, d = "-", -d
			}
			fmt.Printf("   %s%-10s  %10s  %s\n", sign, jackal.FormatSize(d), jackal.FormatSize(c.Bytes), c.Path)
		}
		return nil
	},
}

func openVerdict() (*verdict.Store, verdict.Probe, error) {
	probe, err := verdict.DefaultProbe()
	if err != nil {
		return nil, verdict.Probe{}, err
	}
	store, err := verdict.Load(verdict.DefaultStorePath(probe.Home))
	return store, probe, err
}

func init() {
	verdictWeighCmd.Flags().BoolVar(&verdictSensitive, "sensitive", false, "require 0.98 confidence instead of 0.90")
	f := verdictRecordCmd.Flags()
	f.BoolVar(&verdictGo, "go", false, "the path may be cleaned")
	f.BoolVar(&verdictNoGo, "nogo", false, "the path must stay")
	f.BoolVar(&verdictNever, "never", false, "never clean this path or anything under it")
	f.StringVar(&verdictBy, "by", "", `who gave the verdict: "owner" or the owning lane/app id`)
	f.StringVar(&verdictOwner, "owner", "", "the lane or app the path belongs to")
	f.BoolVar(&verdictGeneralize, "generalize", false, "also cover dated/hashed siblings of this path (default: this exact path only)")
	f.StringVar(&verdictOwnerRef, "owner-ref", "", "router item id of the owner's decision (required with --by owner)")
	verdictLearnCmd.Flags().IntVar(&verdictTop, "top", 15, "how many folders to show (0 = all)")
	anubisVerdictCmd.AddCommand(verdictWeighCmd, verdictRecordCmd, verdictPatternsCmd, verdictLearnCmd)
	anubisCmd.AddCommand(anubisVerdictCmd)
}
