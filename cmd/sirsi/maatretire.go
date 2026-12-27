package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
)

const retireCommand = "sirsi maat repair retire-service"

// retireGrant accepts only the listed owner, and only for a label that is
// neither fabric nor anyone's maintenance service.
func retireGrant(reg *router.Registry, actor, label string) error {
	if err := setup.RetirableLabel(label); err != nil {
		return err
	}
	for _, cfg := range reg.Agents {
		if slices.Contains(cfg.LifecycleServices, label) {
			return fmt.Errorf("retire service: %s is a maintained service in lifecycle_services and is never retired this way", label)
		}
	}
	if !slices.Contains(reg.Agents[actor].RetireServices, label) {
		return fmt.Errorf("retire service: only the owning agent may retire %s, and %s does not list it in retire_services", label, actor)
	}
	return nil
}

func authorizeRetire(ctx context.Context, label string) (string, error) {
	return authorizeRetireWith(ctx, label, func(routerRoot string) bool {
		_, pinned, _ := router.RegistryPinStatus(routerRoot)
		return pinned
	}, readOwnThread)
}

func authorizeRetireWith(ctx context.Context, label string, pinned func(string) bool, read ownThreadReader) (string, error) {
	return authorizeOwnThread(ctx, func(reg *router.Registry, routerRoot, actor string) error {
		// The reviewed, pinned copy of the list; never a checkout anyone can edit.
		if !pinned(routerRoot) {
			return errors.New("retire service: the agent registry is not pinned; refusing to trust a working copy")
		}
		return retireGrant(reg, actor, label)
	}, read)
}

func newRetireServiceCmd(authorize func(context.Context, string) (string, error), retirer func(string) (setup.ServiceRetirer, error), record func(maat.DiagnosticRepair) error) *cobra.Command {
	var confirm, restore bool
	var binding string
	c := &cobra.Command{
		Use:   "retire-service <label>",
		Short: "Retire one launchd service you own, keeping the way back (preview by default)",
		Args:  cobra.ExactArgs(1),
	}
	c.Flags().BoolVar(&confirm, "confirm", false, "act on the previewed service")
	c.Flags().StringVar(&binding, "binding", "", "exact binding from the latest preview")
	c.Flags().BoolVar(&restore, "restore", false, "bring a retired service back from its evidence")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if confirm != (binding != "") {
			return errors.New("retire service: --confirm and --binding go together; preview first")
		}
		label := args[0]
		if err := setup.RetirableLabel(label); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Second)
		defer cancel()
		owner, err := authorize(ctx, label)
		if err != nil {
			return err
		}
		r, err := retirer(router.MachineID())
		if err != nil {
			return err
		}
		rep, runErr := r.Run(ctx, label, owner, binding, restore)
		if rep.Binding == "" {
			return runErr
		}
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(rep); err != nil {
			return errors.Join(runErr, err)
		}
		if !rep.Applied {
			return runErr
		}
		determination, detail := "resolved", fmt.Sprintf("%s %s by %s; evidence %s", rep.Action, label, owner, rep.Evidence)
		if runErr != nil {
			determination, detail = "failed", detail+": "+runErr.Error()
		}
		return errors.Join(runErr, record(maat.DiagnosticRepair{
			Check: "retire-service:" + label, Operation: retireCommand,
			Before: "binding " + binding, After: rep.State, Determination: determination, Detail: detail,
		}))
	}
	return c
}

func init() {
	maatRepairCmd.AddCommand(newRetireServiceCmd(authorizeRetire, setup.NativeServiceRetirer, func(repair maat.DiagnosticRepair) error {
		journal, err := newMaatDecisionJournal()
		if err != nil {
			return err
		}
		_, err = maat.RecordDiagnosticRepair(journal, retireCommand, repair)
		return err
	}))
}
