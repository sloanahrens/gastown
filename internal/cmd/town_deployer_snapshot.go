package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/workspace"
)

// deployerSnapshotFiles returns the deployer's plan inputs from the town at
// townRoot, keyed by their path relative to it, and writes nothing: the
// recorded render flags with dir and out emptied, the image values and the
// secrets manifest byte for byte, and settings/daemon.env rebuilt sorted from
// containerEnv. It refuses, returning no files, on a missing or unmounted
// record, an unreadable input, a secret-named key, or a newline value.
func deployerSnapshotFiles(townRoot string, containerEnv func(string) (map[string]string, error)) (map[string][]byte, error) {
	gastownDir := filepath.Join(townRoot, "gastown")
	recordPath := renderFlagsPathIn(townRoot)
	flags, ok, err := loadRenderFlags(recordPath)
	if err != nil {
		return nil, fmt.Errorf("gt town deployer snapshot: %w", err)
	}
	if !ok {
		return nil, fmt.Errorf("gt town deployer snapshot: no render has recorded its flags at %s", recordPath)
	}
	if !flags.mountedSecretsGiven {
		return nil, fmt.Errorf("gt town deployer snapshot: the recorded flags %s were given without --mounted-secrets, so the render would probe a config directory the deployer cannot read", recordPath)
	}
	rec := flags.record()
	rec.Dir, rec.Out = "", ""
	// The record holds only strings, bools, ints and a string slice, so it encodes.
	record, _ := json.MarshalIndent(rec, "", "  ")
	// Each key is the relative form of the path the town reads: the path
	// function's answer with the root emptied, and the same filepath.Join for
	// the secrets manifest.
	files := map[string][]byte{renderFlagsPathIn(""): record}
	for _, in := range []struct{ rel, path string }{
		{imagevalues.PathIn("gastown"), imagevalues.PathIn(gastownDir)},
		{filepath.Join("gastown", secretsManifestRelPath), filepath.Join(gastownDir, secretsManifestRelPath)},
	} {
		data, err := os.ReadFile(in.path)
		if err != nil {
			return nil, fmt.Errorf("gt town deployer snapshot: read %s: %w", in.path, err)
		}
		files[in.rel] = data
	}
	envPath := config.DaemonEnvPath(townRoot)
	env, err := containerEnv(townRoot)
	if err != nil {
		return nil, fmt.Errorf("gt town deployer snapshot: read the daemon environment %s: %w", envPath, err)
	}
	var daemonEnv []byte
	for _, name := range slices.Sorted(maps.Keys(env)) {
		value := env[name]
		if config.SecretNamePattern.MatchString(name) {
			return nil, fmt.Errorf("gt town deployer snapshot: the daemon environment %s key %q is secret-named", envPath, name)
		}
		if strings.Contains(value, "\n") {
			return nil, fmt.Errorf("gt town deployer snapshot: the daemon environment %s key %q holds a newline", envPath, name)
		}
		daemonEnv = append(append(append(append(daemonEnv, name...), '='), value...), '\n')
	}
	files[config.DaemonEnvPath("")] = daemonEnv
	return files, nil
}

var townDeployerSnapshotCmd = &cobra.Command{
	Use:   "snapshot",
	Short: "Write the deployer's plan inputs into --out",
	Long: `Write the deployer's plan inputs into --out under their town-relative
paths. --out must be an absolute directory that exists; a refusal writes nothing.
A write that fails partway leaves the files written before it in --out.
It sets mode 0755 on the directories it writes into under --out, ones already there included.`,
	Args: cobra.NoArgs,
	RunE: runTownDeployerSnapshot,
}

func init() {
	townDeployerCmd.AddCommand(townDeployerSnapshotCmd)
	townDeployerSnapshotCmd.Flags().String("out", "", "the existing, absolute directory the files are written under (required)")
	_ = townDeployerSnapshotCmd.MarkFlagRequired("out")
	townDeployerSnapshotCmd.Flags().String("kubeconfig", "", "the kubeconfig the daemon pod's image values are read through (default: the town's deployer-ops-current gt-deployer-ops.kubeconfig)")
	townDeployerSnapshotCmd.Flags().String("people-eater-image", "", "the live people-eater image to accept as the intended change; must equal the recorded people_eater_image")
}

// imageValuesReadWait bounds the pod read of the image values file before the
// first write, so a wedged kubectl exec cannot hold the snapshot there.
const imageValuesReadWait = 30 * time.Second

// townDeployerSnapshotEnv is what `gt town deployer snapshot` reads: the flag,
// the host seams and the output, so a test drives every refusal.
type townDeployerSnapshotEnv struct {
	out         string
	kubeconfig  string // empty for the town's deployer-ops-current kubeconfig
	peopleImage string // --people-eater-image
	getenv      func(string) string
	findTown    func() (string, error)
	chmod       func(string, fs.FileMode) error
	write       func(path string, data []byte) error
	rename      func(oldpath, newpath string) error
	podReadFile func(ctx context.Context, kubeconfig, path string) ([]byte, error)
	podList     func(ctx context.Context, kubeconfig string) ([]byte, error)
	w           io.Writer
}

func runTownDeployerSnapshot(cmd *cobra.Command, _ []string) error {
	out, err := cmd.Flags().GetString("out")
	if err != nil {
		return fmt.Errorf("reading --out: %w", err)
	}
	kubeconfig, err := cmd.Flags().GetString("kubeconfig")
	if err != nil {
		return fmt.Errorf("reading --kubeconfig: %w", err)
	}
	peopleEaterImage, err := cmd.Flags().GetString("people-eater-image")
	if err != nil {
		return fmt.Errorf("reading --people-eater-image: %w", err)
	}
	return runTownDeployerSnapshotIn(townDeployerSnapshotEnv{out: out, kubeconfig: kubeconfig, peopleImage: peopleEaterImage, getenv: os.Getenv,
		findTown: workspace.FindFromCwdOrError, chmod: os.Chmod, write: snapshotWrite, rename: os.Rename, podReadFile: snapshotPodRead((*exec.Cmd).Run), podList: snapshotPodList((*exec.Cmd).Run), w: cmd.OutOrStdout()})
}

// snapshotPodRead reads a file in the daemon pod through the kubeconfig; run starts kubectl.
func snapshotPodRead(run func(*exec.Cmd) error) func(ctx context.Context, kubeconfig, path string) ([]byte, error) {
	return func(ctx context.Context, kubeconfig, path string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, imageValuesReadWait)
		defer cancel()
		out, _, err := runKubeClient(ctx, kubeconfig, nil, []string{"-n", "gt", "exec", "-i", "deploy/daemon", "-c", "daemon", "--", "cat", "--", path}, run)
		return out, err
	}
}

// snapshotPodList lists the pods in namespace gt through the kubeconfig; run starts kubectl.
func snapshotPodList(run func(*exec.Cmd) error) func(ctx context.Context, kubeconfig string) ([]byte, error) {
	return func(ctx context.Context, kubeconfig string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, imageValuesReadWait)
		defer cancel()
		out, _, err := runKubeClient(ctx, kubeconfig, nil, []string{"-n", "gt", "get", "pods", "-o", "json"}, run)
		return out, err
	}
}

// snapshotContainerEnvFrom is containerEnvFor over the host's settings, except
// settings/config.json, which podRead reads from the daemon pod: the pod's copy
// is the town's, and a link to the file is read at its target.
func snapshotContainerEnvFrom(podRead func(path string) ([]byte, error)) func(string) (map[string]string, error) {
	return func(root string) (map[string]string, error) {
		configPath := config.TownSettingsPath(root)
		configTarget, err := filepath.EvalSymlinks(configPath)
		if err != nil {
			configTarget = configPath
		}
		return containerEnvFor(root, config.LoadDaemonEnv, settingsFS{readDir: os.ReadDir, eval: filepath.EvalSymlinks,
			read: func(path string) ([]byte, error) {
				if path == configPath || path == configTarget {
					return podRead(path)
				}
				return os.ReadFile(path)
			}})
	}
}

// snapshotWrite writes one snapshot file at path with mode 0644.
func snapshotWrite(path string, data []byte) error {
	return atomicfile.WriteFile(path, data, 0o644)
}

type snapshotPodItems struct {
	Items []snapshotPod `json:"items"`
}
type snapshotPod struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
	Spec struct {
		Containers []snapshotContainer `json:"containers"`
	} `json:"spec"`
}
type snapshotContainer struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

// snapshotPeopleEaterImage refuses when the recorded people_eater_image differs from a pending or running people-eater pod's image unless --people-eater-image equals the record to name the change as intended.
func snapshotPeopleEaterImage(record []byte, flag string, pods snapshotPodItems) error {
	var rec renderFlagsRecord
	if err := json.Unmarshal(record, &rec); err != nil {
		return fmt.Errorf("gt town deployer snapshot: decoding the recorded flags: %w", err)
	}
	// A recorded empty value checks nothing.
	if rec.PeopleEaterImage == "" {
		return nil
	}
	if flag != "" && flag != rec.PeopleEaterImage {
		return fmt.Errorf("gt town deployer snapshot: --people-eater-image %s differs from the recorded people_eater_image %s: pass the recorded image if the change is meant, or if the record is stale, correct people_eater_image in the daemon pod's render-flags.json and take the snapshot again", flag, rec.PeopleEaterImage)
	}
	sawPod := false
	for _, pod := range pods.Items {
		// Funnel pods are skipped: a finished funnel Job keeps an older image.
		if !strings.HasPrefix(pod.Metadata.Name, k8speopleeater.Name+"-") || strings.HasPrefix(pod.Metadata.Name, k8speopleeater.FunnelName+"-") {
			continue
		}
		if pod.Status.Phase != "Pending" && pod.Status.Phase != "Running" {
			continue
		}
		sawPod = true
		image := ""
		for _, c := range pod.Spec.Containers {
			if c.Name == k8speopleeater.Name {
				image = c.Image
			}
		}
		if image == "" {
			return fmt.Errorf("gt town deployer snapshot: the people-eater pod %s has no %s container image to compare with the recorded people_eater_image %s", pod.Metadata.Name, k8speopleeater.Name, rec.PeopleEaterImage)
		}
		if flag == rec.PeopleEaterImage || image == rec.PeopleEaterImage {
			continue
		}
		return fmt.Errorf("gt town deployer snapshot: the recorded people_eater_image %s differs from the live people-eater image %s: if the change is meant, pass --people-eater-image %s; if the record is stale, correct people_eater_image in the daemon pod's render-flags.json and take the snapshot again", rec.PeopleEaterImage, image, rec.PeopleEaterImage)
	}
	if flag == rec.PeopleEaterImage || sawPod {
		return nil
	}
	return fmt.Errorf("gt town deployer snapshot: the recorded people_eater_image %s is set but the cluster runs no pending or running people-eater pod and no --people-eater-image was given: if the change is meant, pass --people-eater-image %s; if the record is stale, correct people_eater_image in the daemon pod's render-flags.json and take the snapshot again", rec.PeopleEaterImage, rec.PeopleEaterImage)
}

// runTownDeployerSnapshotIn refuses before reading the town, so it writes
// nothing on a refusal.
func runTownDeployerSnapshotIn(env townDeployerSnapshotEnv) error {
	if env.getenv(podEnv) != "" {
		return fmt.Errorf("gt town deployer snapshot refuses inside a pod, where %s is set", podEnv)
	}
	if env.out == "" {
		return fmt.Errorf("gt town deployer snapshot needs --out")
	}
	if !filepath.IsAbs(env.out) {
		return fmt.Errorf("--out %q is not absolute", env.out)
	}
	if _, err := os.Stat(env.out); err != nil {
		return fmt.Errorf("--out %s: %w", env.out, err)
	}
	townRoot, err := env.findTown()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	kubeconfig := env.kubeconfig
	if kubeconfig == "" {
		kubeconfig = filepath.Join(townRoot, ".runtime", "overseer", "deployer-ops-current", "gt-deployer-ops.kubeconfig")
	}
	containerEnv := snapshotContainerEnvFrom(func(path string) ([]byte, error) {
		return env.podReadFile(context.Background(), kubeconfig, path)
	})
	files, err := deployerSnapshotFiles(townRoot, containerEnv)
	if err != nil {
		return err
	}
	// Parsed from the bytes written below, before the first write, so a values
	// file with no readable commit refuses with --out untouched.
	images, err := imagevalues.Parse(files[imagevalues.PathIn("gastown")])
	if err != nil {
		return fmt.Errorf("gt town deployer snapshot: the image values %s: %w",
			filepath.Join(townRoot, imagevalues.PathIn("gastown")), err)
	}
	// The Mac's copy must match the daemon pod's, the live one: a plan from a
	// stale copy would roll the town back to older images.
	imagesPath := filepath.Join(townRoot, imagevalues.PathIn("gastown"))
	// A roll between plans and applies the images out from under the plan, so a
	// gt-update pod still Pending or Running refuses before any write.
	podList, err := env.podList(context.Background(), kubeconfig)
	if err != nil {
		return fmt.Errorf("gt town deployer snapshot: listing the pods in namespace gt: %w", err)
	}
	var pods snapshotPodItems
	if err := json.Unmarshal(podList, &pods); err != nil {
		return fmt.Errorf("gt town deployer snapshot: the pod list in namespace gt does not parse: %w", err)
	}
	for _, pod := range pods.Items {
		if strings.HasPrefix(pod.Metadata.Name, "gt-update-") && (pod.Status.Phase == "Pending" || pod.Status.Phase == "Running") {
			return fmt.Errorf("gt town deployer snapshot: the roll pod %s is %s; wait for the roll to finish before taking the snapshot", pod.Metadata.Name, pod.Status.Phase)
		}
	}
	if err := snapshotPeopleEaterImage(files[renderFlagsPathIn("")], env.peopleImage, pods); err != nil {
		return err
	}
	podFile, err := env.podReadFile(context.Background(), kubeconfig, imagesPath)
	if err != nil {
		return fmt.Errorf("gt town deployer snapshot: reading the image values file %s in the daemon pod: %w", imagesPath, err)
	}
	refreshed := ""
	if !bytes.Equal(files[imagevalues.PathIn("gastown")], podFile) {
		podImages, err := imagevalues.Parse(podFile)
		if err != nil {
			return fmt.Errorf("gt town deployer snapshot: the image values file %s differs from the daemon pod's copy, and the pod's copy does not parse: copy the pod's file over %s on the Mac, then run the snapshot again", imagesPath, imagesPath)
		}
		if podImages.Commit == images.Commit {
			return fmt.Errorf("gt town deployer snapshot: the image values file %s differs from the daemon pod's copy under the same commit %s: a digest changed under one commit is a finding, not a roll, so the snapshot copies nothing", imagesPath, images.Commit)
		}
		tmp := imagesPath + ".tmp"
		if err := env.write(tmp, podFile); err != nil {
			return fmt.Errorf("writing the Mac image values copy %s: %w", tmp, err)
		}
		if err := env.rename(tmp, imagesPath); err != nil {
			return fmt.Errorf("replacing the Mac image values copy %s: %w", imagesPath, err)
		}
		refreshed = fmt.Sprintf("refreshed the Mac image values copy %s from the daemon pod: commit %s -> %s\n", imagesPath, images.Commit, podImages.Commit)
		images = podImages
		files[imagevalues.PathIn("gastown")] = podFile
	}
	names := slices.Sorted(maps.Keys(files))
	for _, rel := range names {
		if dir := filepath.Dir(rel); dir != "." {
			if err := makeSnapshotDirs(env.chmod, env.out, dir); err != nil {
				return err
			}
		}
		path := filepath.Join(env.out, rel)
		if err := env.write(path, files[rel]); err != nil {
			return fmt.Errorf("writing the snapshot file %s: %w", path, err)
		}
	}
	if _, err := fmt.Fprintf(env.w, "%s%s\nimages from commit %s\n", refreshed, strings.Join(names, "\n"), images.Commit); err != nil {
		return fmt.Errorf("printing the snapshot names and the image values commit: %w", err)
	}
	return nil
}

// makeSnapshotDirs makes rel under root one component at a time and sets the
// mode of each directory it reaches to 0755, including one already present:
// MkdirAll's mode is cut by the umask, and the deployer must read.
func makeSnapshotDirs(chmod func(string, fs.FileMode) error, root, rel string) error {
	dir := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("making the snapshot directory %s: %w", dir, err)
		}
		if err := chmod(dir, 0o755); err != nil {
			return fmt.Errorf("setting the mode of the snapshot directory %s: %w", dir, err)
		}
	}
	return nil
}
