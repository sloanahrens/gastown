package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"

	"github.com/spf13/cobra"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/forwardwrap"
)

// forwardLoopbackBind is the only address the forward listens on. The dashboard
// is reached from the Mac itself, so a wider bind would expose it to the network.
const forwardLoopbackBind = "127.0.0.1"

// forwardPATH is the PATH the job runs under. launchd gives a job only the system
// directories, which do not hold a Homebrew kubectl.
const forwardPATH = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

// forwardKubectl is the client the job runs. The plist names it by the absolute
// path the lookup resolves it to, so the wrapper does not rely on the job's PATH.
const forwardKubectl = "kubectl"

// forwardDNSLabel is an RFC 1123 label. The Service and namespace names reach an
// argv element and a launchd label, so they are checked against it first.
var forwardDNSLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// forwardXMLEscaper escapes the characters that are special in an XML text node.
// text/template does not escape XML, so each value passes through it.
var forwardXMLEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

// forwardPlistTemplate is the job's property list.
const forwardPlistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>{{xmlText .Label}}</string>
	<key>ProgramArguments</key>
	<array>
{{- range .Args}}
		<string>{{xmlText .}}</string>
{{- end}}
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>{{xmlText .PATH}}</string>
{{- if .Kubeconfig}}
		<key>KUBECONFIG</key>
		<string>{{xmlText .Kubeconfig}}</string>
{{- end}}
	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>StandardOutPath</key>
	<string>{{xmlText .LogOut}}</string>
	<key>StandardErrorPath</key>
	<string>{{xmlText .LogErr}}</string>
</dict>
</plist>
`

var forwardPlistTmpl = template.Must(template.New("plist").
	Funcs(template.FuncMap{"xmlText": forwardXMLEscaper.Replace}).
	Parse(forwardPlistTemplate))

var townForwardCmd = &cobra.Command{
	Use:   "forward",
	Short: "Port-forward a control-cluster Service to a loopback port on the Mac",
	RunE:  requireSubcommand,
}

// forwardPlistFlags are the flags of `gt town forward plist`.
type forwardPlistFlags struct {
	service       string
	context       string
	namespace     string
	bind          string
	port          int
	kubeconfig    string
	kubeconfigSet bool
}

// forwardPlistView is the data the property list template reads.
type forwardPlistView struct {
	Label      string
	Args       []string
	PATH       string
	Kubeconfig string
	LogOut     string
	LogErr     string
}

func init() {
	townForwardCmd.AddCommand(newForwardPlistCmd(os.UserHomeDir, exec.LookPath))
	townForwardCmd.AddCommand(newForwardBdGatewayCmd(os.UserHomeDir, exec.LookPath))
	townCmd.AddCommand(townForwardCmd)
}

// newForwardPlistCmd builds `plist`, which prints the launchd job and loads
// nothing. home supplies the directory the job's logs go under and lookPath finds
// the client the job runs; a test passes its own for both.
func newForwardPlistCmd(home func() (string, error), lookPath func(string) (string, error)) *cobra.Command {
	var f forwardPlistFlags
	c := &cobra.Command{
		Use:   "plist",
		Short: "Print the launchd job that port-forwards a Service to a loopback port",
		Long: `Print a launchd property list for a job that forwards one Running pod of
--service to 127.0.0.1:--port, restarting it if it exits. The job logs under
~/gt/daemon.

The job runs a wrapper that picks the pod by the label
app.kubernetes.io/name=<service> and forwards --port on that pod, so a roll ends
the old forward and the restart resolves a new pod.

The job runs the kubectl found on PATH, named in the plist by its absolute path:
launchd does not search PATH for a job's program.

With --kubeconfig, the job sets KUBECONFIG to that absolute path in its environment.

The command only prints. The plist and the dashboard URL go to stdout and stderr;
nothing is loaded into launchd and no cluster is contacted.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f.kubeconfigSet = cmd.Flags().Changed("kubeconfig")
			return printForwardPlist(cmd, home, lookPath, f, "dashboard")
		},
	}
	c.Flags().StringVar(&f.service, "service", "",
		"the Service to forward, a DNS label (required)")
	c.Flags().StringVar(&f.context, "context", "",
		"the kube context the forward runs against (required; a shell default is not trusted)")
	c.Flags().StringVar(&f.namespace, "namespace", "gt",
		"the namespace the Service lives in, a DNS label")
	c.Flags().StringVar(&f.bind, "bind", forwardLoopbackBind,
		"the address the forward listens on; only 127.0.0.1 is accepted")
	c.Flags().IntVar(&f.port, "port", 0,
		"the pod's port and the local port, 1 to 65535 (required)")
	c.Flags().StringVar(&f.kubeconfig, "kubeconfig", "",
		"an absolute path to the kubeconfig the job's kubectl reads (optional)")
	return c
}

// newForwardBdGatewayCmd builds `bd-gateway`, which prints the launchd job that
// forwards the bd gateway Service to 127.0.0.1:7440. The Service, port and bind are
// fixed; --context, --namespace and --kubeconfig are the only inputs, as in `plist`.
func newForwardBdGatewayCmd(home func() (string, error), lookPath func(string) (string, error)) *cobra.Command {
	var f forwardPlistFlags
	c := &cobra.Command{
		Use:   "bd-gateway",
		Short: "Print the launchd job that forwards the bd gateway to 127.0.0.1:7440",
		Long: `Print a launchd property list for a job that forwards the bd-gateway
Service to 127.0.0.1:7440, restarting it if it exits. The job logs under
~/gt/daemon as forward-bd-gateway.log and forward-bd-gateway.err.log.

The command only prints. The plist and the gateway URL go to stdout and stderr;
nothing is loaded into launchd and no cluster is contacted.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f.service = k8sdaemon.BdGatewayName
			f.port = k8sdaemon.BdGatewayPort
			f.bind = forwardLoopbackBind
			f.kubeconfigSet = cmd.Flags().Changed("kubeconfig")
			return printForwardPlist(cmd, home, lookPath, f, "bd gateway")
		},
	}
	c.Flags().StringVar(&f.context, "context", "",
		"the kube context the forward runs against (required; a shell default is not trusted)")
	c.Flags().StringVar(&f.namespace, "namespace", k8sdaemon.DefaultNamespace,
		"the namespace the bd-gateway Service lives in, a DNS label")
	c.Flags().StringVar(&f.kubeconfig, "kubeconfig", "",
		"an absolute path to the kubeconfig the job's kubectl reads (optional)")
	return c
}

// printForwardPlist validates f, resolves the job's paths and writes the plist to
// the command's stdout and the URL to its stderr, under urlName. Nothing is written
// when a check fails.
func printForwardPlist(cmd *cobra.Command, home func() (string, error), lookPath func(string) (string, error), f forwardPlistFlags, urlName string) error {
	if err := f.validate(); err != nil {
		return err
	}
	dir, err := home()
	if err != nil {
		return fmt.Errorf("HOME cannot be found, so the job's log paths cannot be set: %w", err)
	}
	kubectl, err := lookPath(forwardKubectl)
	if err != nil {
		return fmt.Errorf("%s cannot be found, so its absolute path is unknown and the plist cannot be written without it: %w", forwardKubectl, err)
	}
	if !filepath.IsAbs(kubectl) {
		return fmt.Errorf("%s resolved to %q, which is not an absolute path, so launchd cannot run the job", forwardKubectl, kubectl)
	}
	if err = writeForwardPlist(cmd.OutOrStdout(), dir, kubectl, f); err != nil {
		return err
	}
	if _, err = fmt.Fprintf(cmd.ErrOrStderr(), "%s URL: http://%s:%d/\n", urlName, f.bind, f.port); err != nil {
		return fmt.Errorf("writing the URL: %w", err)
	}
	return nil
}

// validate refuses a flag the job cannot run with, before anything is printed.
func (f forwardPlistFlags) validate() error {
	switch {
	case !forwardDNSLabel.MatchString(f.service):
		return fmt.Errorf("--service %q is not a DNS label: use the Service's name, lowercase letters, digits and hyphens", f.service)
	case strings.TrimSpace(f.context) == "":
		return errors.New("--context is required: name the kube context; a shell default context is not trusted")
	case strings.HasPrefix(f.context, "-"):
		return fmt.Errorf("--context %q starts with -, so it would read as a flag", f.context)
	case !forwardDNSLabel.MatchString(f.namespace):
		return fmt.Errorf("--namespace %q is not a DNS label", f.namespace)
	case f.bind != forwardLoopbackBind:
		return fmt.Errorf("--bind %q is refused: the forward listens on %s only, so the dashboard is not exposed beyond the Mac", f.bind, forwardLoopbackBind)
	case f.port < 1 || f.port > 65535:
		return fmt.Errorf("--port %d is outside 1 to 65535", f.port)
	case f.kubeconfigSet && strings.TrimSpace(f.kubeconfig) == "":
		return errors.New("--kubeconfig is empty: give an absolute path, or omit the flag")
	case strings.HasPrefix(f.kubeconfig, "-"):
		return fmt.Errorf("--kubeconfig %q starts with -, so it would read as a flag", f.kubeconfig)
	case f.kubeconfig != "" && !filepath.IsAbs(f.kubeconfig):
		return fmt.Errorf("--kubeconfig %q is not an absolute path", f.kubeconfig)
	}
	return nil
}

// writeForwardPlist writes the property list for f to w, with its logs under home.
// kubectl is the client's absolute path, the wrapper's first positional value.
// The template writes straight to w, so a failed write surfaces here.
func writeForwardPlist(w io.Writer, home, kubectl string, f forwardPlistFlags) error {
	logBase := filepath.Join(home, "gt", "daemon", "forward-"+f.service)
	view := forwardPlistView{
		Label: "com.gastown.forward-" + f.service,
		Args: []string{
			"/bin/sh",
			"-c",
			forwardwrap.Script,
			"sh",
			kubectl,
			f.context,
			f.namespace,
			f.service,
			f.bind,
			fmt.Sprintf("%d", f.port),
		},
		PATH:       forwardPATH,
		Kubeconfig: f.kubeconfig,
		LogOut:     logBase + ".log",
		LogErr:     logBase + ".err.log",
	}
	if err := forwardPlistTmpl.Execute(w, view); err != nil {
		return fmt.Errorf("writing the plist: %w", err)
	}
	return nil
}
