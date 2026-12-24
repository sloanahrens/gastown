package townreboot

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// clusterWorkloads are the Deployments a drained stop may leave scaled to
// zero, in the order the check reports them (gt-fvna6b).
var clusterWorkloads = []string{k8sdaemon.Name, k8sdaemon.DashboardName}

// replicasDeployment is the part of a Deployment the replicas check reads: the
// desired count and the count the status reports ready.
type replicasDeployment struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		// A pointer, so an absent spec.replicas is nil and reads as an unknown
		// count rather than the 0 a drained stop leaves (gt-k59lbc).
		Replicas *int `json:"replicas"`
	} `json:"spec"`
	Status struct {
		ReadyReplicas int `json:"readyReplicas"`
	} `json:"status"`
}

// replicasList is the items array of kubectl get deploy's JSON.
type replicasList struct {
	Items []replicasDeployment `json:"items"`
}

// forwardProbeURL is the dashboard's state feed on the Mac's local port, the
// address the forward serves while its job holds it (docs/architecture.md),
// asking for the health-only wait.
const forwardProbeURL = "http://127.0.0.1:8787/api/state?wait=health"

// forwardFix is the repair when the forward does not answer: print the job
// whose reload restarts it; the reload itself runs on the Mac.
const forwardFix = "gt town forward plist"

// replicasScaleFix is the repair for a Deployment a drained stop scaled to
// zero: scale it back to one.
func replicasScaleFix(name string) string {
	return fmt.Sprintf("kubectl --context gt-deployer-ops -n %s scale deploy/%s --replicas=1",
		k8sdaemon.DefaultNamespace, name)
}

// ReplicasCheck reads the daemon and dashboard Deployments and passes when each
// runs its desired replicas with every one ready; a Deployment a drained stop
// scaled to zero is the operations doc's step 6 (gt-fvna6b). A Deployment with
// no spec.replicas fails as an unknown count, never as a drained stop (gt-k59lbc).
func ReplicasCheck(run Runner) Check {
	return Check{
		Name: "6 replicas",
		Run: func(ctx context.Context) Result {
			if run == nil {
				// A check built without a runner is a wiring bug; a panic here
				// would hide every check after it (gt-k3bf8x).
				return Result{Detail: "no runner configured"}
			}
			out, err := run(ctx, "kubectl", "--context", "colima-gt-control",
				"-n", k8sdaemon.DefaultNamespace, "get", "deploy",
				k8sdaemon.Name, k8sdaemon.DashboardName, "-o", "json")
			if err != nil {
				// The Deployment list is unknown, so the row says what failed
				// rather than reading an unreadable list as every replica up.
				return Result{Detail: fmt.Sprintf("read deployments: %v", err)}
			}
			var list replicasList
			if err := json.Unmarshal(out, &list); err != nil {
				// An unparseable list says nothing about the replicas, so it is
				// a failed row rather than an empty one that would pass.
				return Result{Detail: fmt.Sprintf("parse deployments: %v", err)}
			}
			byName := make(map[string]replicasDeployment, len(list.Items))
			for _, d := range list.Items {
				byName[d.Metadata.Name] = d
			}
			var problems, fixes, healthy []string
			for _, name := range clusterWorkloads {
				d, found := byName[name]
				if !found {
					// A Deployment the read omitted is not evidence that it is
					// up, so the row says it was not listed.
					problems = append(problems, name+" is not in the deployment list")
					continue
				}
				if d.Spec.Replicas == nil {
					// An absent field is an unknown desired count, not a drained
					// stop, so the row names the field and prints no scale fix.
					problems = append(problems, name+" has no spec.replicas: the desired count is unknown")
					continue
				}
				desired := *d.Spec.Replicas
				if desired < 1 {
					problems = append(problems, fmt.Sprintf(
						"%s has %d replicas: expected after a drained stop, and nothing is running",
						name, desired))
					fixes = append(fixes, replicasScaleFix(name))
					continue
				}
				if d.Status.ReadyReplicas < desired {
					problems = append(problems, fmt.Sprintf("%s %d/%d ready",
						name, d.Status.ReadyReplicas, desired))
					continue
				}
				healthy = append(healthy, fmt.Sprintf("%s %d/%d ready",
					name, d.Status.ReadyReplicas, desired))
			}
			if len(problems) > 0 {
				return Result{Detail: strings.Join(problems, "; "), Fix: strings.Join(fixes, " && ")}
			}
			return Result{OK: true, Detail: strings.Join(healthy, ", ")}
		},
	}
}

// ForwardCheck probes the dashboard's forward and passes when the dashboard
// answers 200 (gt-nxv4vr).
func ForwardCheck(run Runner) Check {
	return Check{
		Name: "9 forward",
		Run: func(ctx context.Context) Result {
			if run == nil {
				// A check built without a runner is a wiring bug; a panic here
				// would hide every check after it.
				return Result{Detail: "no runner configured"}
			}
			// The query keeps the answer within the health wait
			// (internal/dashboard/hub.go, apiStateBound), which curl's 8 s bound
			// exceeds, so a cold dashboard still answers before curl gives up; an
			// error after it is a forward that is not answering (gt-8e94ah).
			out, err := run(ctx, "curl", "--max-time", "8", "-s", "-o", "/dev/null",
				"-w", "%{http_code}", forwardProbeURL)
			status := strings.TrimSpace(string(out))
			switch {
			case err != nil:
				// A probe that failed says nothing about the dashboard, so the
				// row reports the failure rather than the forward being up.
				return Result{
					Detail: fmt.Sprintf("probe %s: %v", forwardProbeURL, err),
					Fix:    forwardFix,
				}
			case status == "":
				// curl answered nothing, so the dashboard's status is unknown.
				return Result{Detail: "the forward answered no status code", Fix: forwardFix}
			case status != "200":
				return Result{
					Detail: fmt.Sprintf("the dashboard answered %s on %s", status, forwardProbeURL),
					Fix:    forwardFix,
				}
			}
			return Result{OK: true, Detail: "the dashboard answered 200 on " + forwardProbeURL}
		},
	}
}

// ClusterChecks returns the cluster checks in the order the operations doc runs
// them: the Forgejo pods, the daemon and dashboard replicas, then the dashboard
// forward (gt-ia7aq7).
func ClusterChecks(run Runner) []Check {
	return []Check{ForgejoCheck(run), ReplicasCheck(run), ForwardCheck(run)}
}
