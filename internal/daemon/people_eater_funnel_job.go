package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	updatejob "github.com/steveyegge/gastown/deploy/k8s/update-job"
)

const (
	// alertKeyPeopleEaterFunnelJob is the escalation key for the newest weekly funnel
	// Job ending Failed; it is outside peopleEaterAlertKeys, which a good service reading clears.
	alertKeyPeopleEaterFunnelJob = "people_eater:funnel_job"
	// alertKeyPeopleEaterFunnelJobUnread is the escalation key for a funnel Job list
	// the patrol could not read or parse; it is outside peopleEaterAlertKeys too.
	alertKeyPeopleEaterFunnelJobUnread = "people_eater:funnel_job_unread"
	// peopleEaterFunnelJobPrefix is the name prefix shared by the weekly funnel Jobs.
	peopleEaterFunnelJobPrefix = "people-eater-funnel-"
)

// checkPeopleEaterFunnelJob reads the cluster's Jobs through the daemon's exec
// seam and raises or clears alertKeyPeopleEaterFunnelJob from the newest weekly
// funnel Job: a True Failed condition escalates naming the Job, a True Complete
// condition clears, and a Job with neither or no funnel Job changes nothing. A
// failed command, a list that is not JSON with an items array, or a funnel Job
// whose creationTimestamp does not parse escalates alertKeyPeopleEaterFunnelJobUnread
// with fixed words and returns an error, leaving alertKeyPeopleEaterFunnelJob as
// it is. Only stdout is parsed; stderr text beside a good list is ignored, and
// no command output is echoed. A parsed list clears alertKeyPeopleEaterFunnelJobUnread.
// The clear and the Failed escalation run independently: a failed clear never
// skips the escalation, and both errors are joined.
func (d *Daemon) checkPeopleEaterFunnelJob(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "kubectl", "get", "jobs", "-n", updatejob.DefaultNamespace, "-o", "json")
	out, _, err := d.runCmd(cmd)
	if err != nil {
		return d.peopleEaterFunnelUnread(ctx, "the kubectl get jobs command failed")
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string `json:"name"`
				CreationTimestamp string `json:"creationTimestamp"`
			} `json:"metadata"`
			Status struct {
				Conditions []updateJobCondition `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return d.peopleEaterFunnelUnread(ctx, "the kubectl get jobs answer is not a Job list")
	}
	if list.Items == nil {
		return d.peopleEaterFunnelUnread(ctx, "the kubectl get jobs answer has no items")
	}
	newest, newestAt := -1, time.Time{}
	for i, j := range list.Items {
		if !strings.HasPrefix(j.Metadata.Name, peopleEaterFunnelJobPrefix) {
			continue
		}
		at, err := time.Parse(time.RFC3339, j.Metadata.CreationTimestamp)
		if err != nil {
			return d.peopleEaterFunnelUnread(ctx, "a funnel Job has an unreadable creationTimestamp")
		}
		if newest < 0 || at.After(newestAt) {
			newest, newestAt = i, at
		}
	}
	name := ""
	failed, complete := false, false
	if newest >= 0 {
		name = list.Items[newest].Metadata.Name
		for _, c := range list.Items[newest].Status.Conditions {
			if c.Status == "True" {
				failed = failed || c.Type == "Failed"
				complete = complete || c.Type == "Complete"
			}
		}
	}
	clears := []string{alertKeyPeopleEaterFunnelJobUnread}
	clearReason := "the weekly funnel Job list was read"
	if complete {
		clears = append(clears, alertKeyPeopleEaterFunnelJob)
		clearReason = fmt.Sprintf("the newest weekly funnel Job %s completed", name)
	}
	var clearErr error
	if err := d.clearAlertsCtx(ctx, clearReason, clears...); err != nil {
		clearErr = fmt.Errorf("clearing the funnel Job alerts: %w", err)
	}
	var escalateErr error
	if failed {
		if err := d.escalateAlertCtx(ctx, alertKeyPeopleEaterFunnelJob, peopleEaterPatrol, fmt.Sprintf("the newest weekly funnel Job %s ended Failed", name)); err != nil {
			escalateErr = fmt.Errorf("filing the %s alert: %w", alertKeyPeopleEaterFunnelJob, err)
		}
	}
	return errors.Join(clearErr, escalateErr)
}

// peopleEaterFunnelUnread escalates alertKeyPeopleEaterFunnelJobUnread with the fixed
// reason why and returns the same text as the tick error; it includes no command output.
func (d *Daemon) peopleEaterFunnelUnread(ctx context.Context, why string) error {
	msg := "the weekly funnel Job could not be read: " + why
	if err := d.escalateAlertCtx(ctx, alertKeyPeopleEaterFunnelJobUnread, peopleEaterPatrol, msg); err != nil {
		return errors.Join(errors.New(msg), fmt.Errorf("filing the %s alert: %w", alertKeyPeopleEaterFunnelJobUnread, err))
	}
	return errors.New(msg)
}
