package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/spf13/cobra"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/workspace"
)

// townClusterRecordLiveCmd records the live cluster's flags as the file
// `gt town cluster drift` renders from.
var townClusterRecordLiveCmd = &cobra.Command{
	Use:   "record-live",
	Short: "Record the live cluster's render flags for the drift compare",
	Long: `Read the live daemon, dashboard, trackerd, bd gateway, tracker backup and
people-eater objects and join their fields into the render's flags for the file
gt town cluster drift reads; an existing record is refused unless --replace is given.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		d := recordLiveDepsFor(cmd.OutOrStdout())
		d.replace = townClusterRecordLiveReplace
		return runTownClusterRecordLive(cmd.Context(), d)
	},
}

// townClusterRecordLiveReplace is --replace.
var townClusterRecordLiveReplace bool

func init() {
	townClusterRecordLiveCmd.Flags().BoolVar(&townClusterRecordLiveReplace, "replace", false,
		"rewrite the recorded render flags file when it already exists")
	townClusterCmd.AddCommand(townClusterRecordLiveCmd)
}

// clusterRecordLiveDeps is the host's town, readers, writer, guard and output.
type clusterRecordLiveDeps struct {
	findTown             func() (string, error)
	readLiveObjects      func(ctx context.Context, d clusterDriftDeps, namespace string) (liveObjects, error)
	liveFlagsFromObjects func(objs liveObjects, namespace string, getenv func(string) string, home func() (string, error)) (clusterRenderFlags, error)
	saveRenderFlags      func(path string, f clusterRenderFlags) error
	loadRenderFlags      func(path string) (clusterRenderFlags, bool, error)
	stat                 func(string) (fs.FileInfo, error)
	getenv               func(string) string
	home                 func() (string, error)
	out                  io.Writer
	replace              bool
}

func recordLiveDepsFor(out io.Writer) clusterRecordLiveDeps {
	return clusterRecordLiveDeps{
		findTown:             workspace.FindFromCwdOrError,
		readLiveObjects:      readLiveObjects,
		liveFlagsFromObjects: liveFlagsFromObjects,
		saveRenderFlags:      saveRenderFlags,
		loadRenderFlags:      loadRenderFlags,
		stat:                 os.Stat,
		getenv:               os.Getenv,
		home:                 os.UserHomeDir,
		out:                  out,
	}
}

// runTownClusterRecordLive writes the flags; an error returns before the
// previous record changes.
func runTownClusterRecordLive(ctx context.Context, deps clusterRecordLiveDeps) error {
	townRoot, err := deps.findTown()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace, so the live render flags cannot be recorded: %w", err)
	}
	path := renderFlagsPathIn(townRoot)
	if !deps.replace {
		_, err := deps.stat(path)
		switch {
		case err == nil:
			return fmt.Errorf("the recorded render flags %s already exist; pass --replace to rewrite them", path)
		case !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("checking the recorded render flags %s: %w", path, err)
		}
	}
	objs, err := deps.readLiveObjects(ctx, realClusterDriftDeps(deps.out), k8sdaemon.DefaultNamespace)
	if err != nil {
		return fmt.Errorf("reading the live objects for the render flags: %w", err)
	}
	flags, err := deps.liveFlagsFromObjects(objs, k8sdaemon.DefaultNamespace, deps.getenv, deps.home)
	if err != nil {
		return fmt.Errorf("joining the live objects into the render flags: %w", err)
	}
	if deps.replace {
		// An absent or unreadable record has nothing to compare: it is overwritten as before.
		old, ok, err := deps.loadRenderFlags(path)
		if err == nil && ok {
			if lost := lostRecordKeys(old, flags); len(lost) > 0 {
				return fmt.Errorf("the recorded render flags %s hold keys the live cluster no longer shows: %s; --replace would drop them. Keep each key: run record-live again once its live object carries it, or re-record it with a render that passes --use-recorded, that key's flag and --record-flags; nothing was written", path, strings.Join(lost, ", "))
			}
		}
	}
	if err := deps.saveRenderFlags(path, flags); err != nil {
		return err
	}
	fmt.Fprintf(deps.out, "%s\nrun gt town cluster drift to compare\n", path)
	return nil
}
