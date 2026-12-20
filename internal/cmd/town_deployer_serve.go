package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/deployerinbox"
)

// reportApplyRenewal keeps a failed renewal on one line and discards the write error so the run continues (gt-kl7e3q).
func reportApplyRenewal(out io.Writer, err error) {
	if err != nil {
		_, _ = fmt.Fprintln(out, "deployer: apply certificate renewal failed: "+oneLine(err.Error()))
	}
}

// serveSteps is the deployer's plan, apply, rollback and record steps. It is
// nil in production, where the run builds the real steps from its flags; a
// test sets it to drive the command's run with its own steps.
var serveSteps deployerinbox.Steps

var townDeployerServeCmd = &cobra.Command{
	Use:   "serve",
	Short: "Answer one request from the deployer's inbox and exit",
	Long: `Answer the oldest request in --inbox once: run its plan, apply or rollback
steps, write the answer into --answers and record the request in <state>/done,
leaving the inbox file where the operator wrote it. A request that is not valid
is refused without a step: it is answered refused and recorded in
<state>/rejected, its inbox file left in place, and the run exits non-zero.

The command runs only as the deployer user named by --as-user, and never inside
a pod: the inbox, answers and state are the host's directories, and the deployer
user owns them.

Examples:
  gt town deployer serve --once --as-user deployer --inbox ~deployer/.gt/deployer/inbox --answers ~deployer/.gt/deployer/answers --state ~deployer/.gt/deployer/state`,
	Args: cobra.NoArgs,
	RunE: runTownDeployerServe,
}

func init() {
	townDeployerCmd.AddCommand(townDeployerServeCmd)
	townDeployerServeCmd.Flags().Bool("once", false, "answer one request and exit; serve refuses without it")
	townDeployerServeCmd.Flags().String("as-user", "", "the deployer user the run acts for (required)")
	townDeployerServeCmd.Flags().String("inbox", "", "the deployer's inbox directory (required)")
	townDeployerServeCmd.Flags().String("answers", "", "the directory answers are written into (required)")
	townDeployerServeCmd.Flags().String("state", "", "the deployer's state directory, holding done/ (required)")
	townDeployerServeCmd.Flags().String("town", "", "the town the plan reads, an absolute path; empty finds the town from the working directory")
	townDeployerServeCmd.Flags().String("cluster", "", "the cluster the plan is for: "+clusterControl+", the default, or "+clusterSbx+", which needs --sbx-inputs")
	townDeployerServeCmd.Flags().String("sbx-inputs", "", "the directory holding the gt-sbx plan's inputs; for --cluster "+clusterSbx+" only, an absolute path")
	for _, name := range []string{"as-user", "inbox", "answers", "state"} {
		_ = townDeployerServeCmd.MarkFlagRequired(name)
	}
}

func runTownDeployerServe(cmd *cobra.Command, _ []string) error {
	return runTownDeployerServeWithHost(cmd, townDeployerServeHost{
		getenv:  os.Getenv,
		current: user.Current,
	})
}

// townDeployerServeHost is what the serve command reads about the host to check
// the running user: the environment and the account. Production fills it from os
// and os/user; a test fills it with a fixed user, so no test reads the
// developer's own identity. The seams are struct fields, not package-level
// variables, which the rig's test policy forbids steering a unit test with.
type townDeployerServeHost struct {
	getenv  func(string) string
	current func() (*user.User, error)
}

// runTownDeployerServeWithHost reads the flags and refuses a bad --cluster and
// --sbx-inputs pair, a pod and a running user other than --as-user before the
// run touches the inbox; the last two follow gt-5wyd9y and gt-n0zcwa.
func runTownDeployerServeWithHost(cmd *cobra.Command, host townDeployerServeHost) error {
	once, err := cmd.Flags().GetBool("once")
	if err != nil {
		return fmt.Errorf("reading --once: %w", err)
	}
	values := make(map[string]string, 7)
	for _, name := range []string{"as-user", "inbox", "answers", "state", "town", "cluster", "sbx-inputs"} {
		v, err := cmd.Flags().GetString(name)
		if err != nil {
			return fmt.Errorf("reading --%s: %w", name, err)
		}
		values[name] = v
	}
	if values["as-user"] == "" {
		return errors.New("gt town deployer serve needs --as-user: the deployer's directories are held by the deployer user")
	}
	cluster, err := servePlanCluster(values["cluster"], values["sbx-inputs"])
	if err != nil {
		return err
	}
	if host.getenv(podEnv) != "" {
		return fmt.Errorf("gt town deployer serve refuses inside a pod, where %s is set: the deployer's inbox, answers and state are the host's directories", podEnv)
	}
	u, err := host.current()
	if err != nil {
		return fmt.Errorf("reading the user gt town deployer serve runs as: %w", err)
	}
	if u.Username != values["as-user"] {
		return fmt.Errorf("gt town deployer serve runs as %q, not --as-user %q: the deployer's directories are held by the deployer user", u.Username, values["as-user"])
	}
	return runTownDeployerServeIn(cmd.Context(), townDeployerServeEnv{
		once:    once,
		town:    values["town"],
		inbox:   values["inbox"],
		answers: values["answers"],
		state:   values["state"],
		steps:   deployerSteps(serveSteps, values["state"], values["inbox"], values["town"], cluster, values["sbx-inputs"]),
		now:     time.Now,
		out:     cmd.OutOrStdout(),
		renew:   serveRenew(cluster, runTownDeployerRenewIn),
	})
}

// serveRenew is the cluster's renewal seam: nil for gt-sbx, gt-deployer-apply
// when due within 480 hours for the control cluster, and a refusal otherwise.
func serveRenew(cluster string, run func(context.Context, townDeployerRenewEnv) error) func(context.Context, io.Writer) error {
	switch cluster {
	case clusterSbx:
		return nil
	case clusterControl:
		return func(ctx context.Context, out io.Writer) error {
			return run(ctx, productionRenewEnv("apply", true, 480*time.Hour, out))
		}
	}
	return func(context.Context, io.Writer) error {
		return fmt.Errorf("gt town deployer serve: --cluster %q has no renewal", cluster)
	}
}

// servePlanCluster checks the run's --cluster and --sbx-inputs pair and returns
// the cluster its plan is for: empty reads as control, and a bad pair is refused
// before the run reads the inbox, so no request is taken.
func servePlanCluster(cluster, sbxInputs string) (string, error) {
	if cluster == "" {
		cluster = clusterControl
	}
	switch {
	case cluster != clusterControl && cluster != clusterSbx:
		return "", fmt.Errorf("gt town deployer serve: --cluster %q is not a cluster the plan knows: want %s or %s, so no request was read", cluster, clusterControl, clusterSbx)
	case cluster == clusterControl && sbxInputs != "":
		return "", fmt.Errorf("gt town deployer serve: --sbx-inputs is for --cluster %s only, so no request was read", clusterSbx)
	case cluster == clusterSbx && sbxInputs == "":
		return "", fmt.Errorf("gt town deployer serve: --cluster %s needs --sbx-inputs, an absolute path, so no request was read", clusterSbx)
	case cluster == clusterSbx && !filepath.IsAbs(sbxInputs):
		return "", fmt.Errorf("gt town deployer serve: --sbx-inputs %q must be an absolute path, so no request was read", sbxInputs)
	}
	return cluster, nil
}

// deployerSteps is the steps a serve run answers with: the injected steps when a
// test sets some, and the real steps built from the flags otherwise.
func deployerSteps(injected deployerinbox.Steps, state, inbox, town, cluster, sbxInputs string) deployerinbox.Steps {
	if injected != nil {
		return injected
	}
	return newRealSteps(state, inbox, town, cluster, sbxInputs)
}

// townDeployerServeEnv is what `gt town deployer serve` runs on: the flags' values
// and the seams, so a test drives every refusal with its own steps.
type townDeployerServeEnv struct {
	once    bool
	town    string // the run's --town, refused when it is not an absolute path
	inbox   string
	answers string
	state   string
	steps   deployerinbox.Steps
	now     func() time.Time
	out     io.Writer
	// readFile reads a request file; nil is os.ReadFile. A test fails it, since a regular file
	// the inbox lists and the daemon cannot read is a race or a permission no unit test may make.
	readFile func(string) ([]byte, error)
	// recordStat checks whether a request is already recorded in done or rejected; nil is os.Lstat, which
	// counts a link as a record. writeRecord writes a record; nil is writeDoneRecord. A test fails either,
	// since a permission or I/O error there is not a state a unit test may make.
	recordStat  func(string) (fs.FileInfo, error)
	writeRecord func(string, []byte) error
	// renew renews the apply certificate once, before the inbox is read; nil means no renewal. Its
	// result is reported by reportApplyRenewal and never changes what the run answers (gt-kvr0ao).
	renew func(ctx context.Context, out io.Writer) error
}

// runTownDeployerServeIn is what `gt town deployer serve` runs. Every refusal
// comes before a step runs, so a refused run changes nothing.
func runTownDeployerServeIn(ctx context.Context, env townDeployerServeEnv) error {
	if !env.once {
		return errors.New("gt town deployer serve needs --once: it answers one request and exits, and no watch loop is built")
	}
	// A relative --town belongs to the working directory, which under launchd is
	// not the town. It is refused before the inbox is read, so the request stays
	// where the next run finds it.
	if env.town != "" && !filepath.IsAbs(env.town) {
		return fmt.Errorf("gt town deployer serve: --town %q must be an absolute path, so no request was read", env.town)
	}
	if env.steps == nil {
		return errors.New("gt town deployer serve has no plan, apply or rollback steps wired, so it answers no request")
	}
	done := filepath.Join(env.state, "done")
	info, err := os.Stat(done)
	if err != nil {
		return fmt.Errorf("gt town deployer serve needs the directory %s to record a handled request in: %w", done, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("gt town deployer serve needs %s to be a directory to record a handled request in", done)
	}
	// The renewal runs after every refusal above and before the inbox is read, so a refused run never renews.
	if env.renew != nil {
		reportApplyRenewal(env.out, env.renew(ctx, env.out))
	}

	recordStat := env.recordStat
	if recordStat == nil {
		recordStat = os.Lstat
	}
	writeRecord := env.writeRecord
	if writeRecord == nil {
		writeRecord = writeDoneRecord
	}
	// os.ReadDir returns the entries sorted by name, and a request's name is its UTC stamp, so the first
	// request-named regular file recorded in neither done nor rejected is the oldest unhandled request;
	// a dotfile, a directory or any name that is not a request's is not one and stays where it is.
	entries, err := os.ReadDir(env.inbox)
	if err != nil {
		return fmt.Errorf("reading the inbox %s: %w", env.inbox, err)
	}
	name := ""
	for _, e := range entries {
		if !e.Type().IsRegular() || !deployerinbox.IsRequestName(e.Name()) {
			continue
		}
		handled, err := requestRecorded(recordStat, e.Name(), done, filepath.Join(env.state, "rejected"))
		if err != nil {
			return err
		}
		if !handled {
			name = e.Name()
			break
		}
	}
	if name == "" {
		if _, err := fmt.Fprintln(env.out, "deployer: no request in the inbox"); err != nil {
			return fmt.Errorf("printing the no-request line: %w", err)
		}
		return nil
	}
	path := filepath.Join(env.inbox, name)
	read := env.readFile
	if read == nil {
		read = os.ReadFile
	}
	data, err := read(path)
	if err != nil {
		return fmt.Errorf("reading the request %s: %w", path, err)
	}
	req, err := deployerinbox.ParseRequest(name, data)
	if err != nil {
		return refuseInvalidRequest(env, name, data, writeRecord, err)
	}

	// An answer already published for this request means an earlier run answered it and its
	// record write failed: running the steps again would plan or apply a second time and
	// WriteAnswer would refuse to publish over the first answer, so the request would be answered
	// on every run. Write the record and run no step.
	answerPath := filepath.Join(env.answers, req.ID+".json")
	if _, err := os.Stat(answerPath); err == nil {
		if err := writeRecord(filepath.Join(done, name), data); err != nil {
			return fmt.Errorf("recording the already answered request %s in %s: %w", path, done, err)
		}
		if _, err := fmt.Fprintf(env.out, "deployer: request %s was already answered at %s; recorded in done\n", req.ID, answerPath); err != nil {
			return fmt.Errorf("the request %s was already answered and is recorded, but printing that failed: %w", req.ID, err)
		}
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("checking whether the request %s already has an answer at %s: %w", req.ID, answerPath, err)
	}

	answer := deployerinbox.Handle(ctx, env.steps, req, env.now())
	if err := deployerinbox.WriteAnswer(deployerinbox.OSAnswerFS{}, env.answers, answer); err != nil {
		return fmt.Errorf("writing the answer to the request %s: %w", req.ID, err)
	}
	// The answer file is world readable, so the step's error goes to the runner's log (gt-8ghj5q).
	// The line is printed before the record: a failed record write leaves the request in the
	// inbox, and the next run records it as already answered and runs no step.
	if answer.Err != nil {
		if _, err := fmt.Fprintf(env.out, "deployer: request %s failed: %s\n", req.ID, oneLine(answer.Err.Error())); err != nil {
			return fmt.Errorf("printing the failed step's reason for the request %s: %w", req.ID, err)
		}
	}
	// A handled request is recorded in done; the operator's inbox file stays where it is.
	if err := writeRecord(filepath.Join(done, name), data); err != nil {
		return fmt.Errorf("recording the request %s in %s: %w", path, done, err)
	}
	if _, err := fmt.Fprintf(env.out, "id: %s\nstatus: %s\nanswer: %s\n", req.ID, answer.Status, filepath.Join(env.answers, req.ID+".json")); err != nil {
		return fmt.Errorf("the request %s is answered, but printing its status failed: %w", req.ID, err)
	}
	return nil
}

// requestRecorded reports whether any of dirs holds the request name, a link included: an earlier run
// handled it. A check that fails for any reason but a missing name is an error, never a guess.
func requestRecorded(recordStat func(string) (fs.FileInfo, error), name string, dirs ...string) (bool, error) {
	for _, dir := range dirs {
		_, err := recordStat(filepath.Join(dir, name))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("checking whether the request %s is recorded in %s: %w", name, dir, err)
		}
	}
	return false, nil
}

// writeDoneRecord creates a record in done or rejected and fails when any entry already holds its name:
// O_EXCL never follows a symbolic link, so a link left there is not written through.
func writeDoneRecord(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	return errors.Join(werr, f.Close())
}

// detailInvalidRequest is the fixed detail of the refusal an invalid request earns. The answer
// file sits where others read, so it carries no part of the request's content, and the reason
// the request failed goes to the command's error instead.
const detailInvalidRequest = "the request file is not valid"

// refuseInvalidRequest answers the oldest request refused and records its bytes in <state>/rejected,
// so no later run takes it. The inbox file stays, and the run returns an error. Nothing is planned or
// applied. The id is the file's stem, which IsRequestName has held to the id pattern, so the answer
// path is never built from the file's content.
func refuseInvalidRequest(env townDeployerServeEnv, name string, data []byte, writeRecord func(string, []byte) error, cause error) error {
	rejected := filepath.Join(env.state, "rejected")
	if _, err := os.Stat(rejected); err != nil {
		return fmt.Errorf("gt town deployer serve needs the directory %s to record an invalid request in: %w", rejected, err)
	}

	id := strings.TrimSuffix(name, ".json")
	answerPath := filepath.Join(env.answers, id+".json")
	// An answer already published means an earlier run answered this request and its record write
	// failed; WriteAnswer would refuse to publish over it, so the record alone finishes the refusal.
	if _, err := os.Stat(answerPath); errors.Is(err, fs.ErrNotExist) {
		answer := deployerinbox.Answer{ID: id, Status: deployerinbox.StatusRefused, Detail: detailInvalidRequest, At: env.now()}
		if err := deployerinbox.WriteAnswer(deployerinbox.OSAnswerFS{}, env.answers, answer); err != nil {
			return fmt.Errorf("writing the refusal of the invalid request %s: %w", id, err)
		}
	} else if err != nil {
		return fmt.Errorf("checking whether the invalid request %s already has an answer at %s: %w", id, answerPath, err)
	}
	if err := writeRecord(filepath.Join(rejected, name), data); err != nil {
		return fmt.Errorf("recording the invalid request %s in %s: %w", name, rejected, err)
	}
	return fmt.Errorf("the oldest request %s is not valid, so it is refused: answer %s, recorded in %s: %w", name, answerPath, rejected, cause)
}
