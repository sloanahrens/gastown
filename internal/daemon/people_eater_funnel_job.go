package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	updatejob "github.com/steveyegge/gastown/deploy/k8s/update-job"
	"github.com/steveyegge/gastown/internal/update"
)

// alertKeyPeopleEaterFunnelJob is the escalation key for the newest weekly funnel
// Job ending Failed; it is outside peopleEaterAlertKeys, which a good service reading clears.
const (
	alertKeyPeopleEaterFunnelJob = "people_eater:funnel_job"
	peopleEaterFunnelJobPrefix   = "people-eater-funnel-"
)

// checkPeopleEaterFunnelJob raises or clears alertKeyPeopleEaterFunnelJob from the newest
// weekly funnel Job's conditions: Failed status True escalates naming the Job, Complete
// status True clears, a Job with neither or no funnel Job changes nothing, and a list
// that fails or does not parse errors without raising or clearing or echoing output.
func (d *Daemon) checkPeopleEaterFunnelJob(ctx context.Context) error {
	run := d.peopleEaterFunnelRun
	if run == nil {
		run = update.ExecRun
	}
	out, exit, err := run(ctx, "", nil, "kubectl", "get", "jobs", "-n", updatejob.DefaultNamespace, "-o", "json")
	if err != nil {
		return fmt.Errorf("running kubectl get jobs: %w", err)
	}
	if exit != 0 {
		return fmt.Errorf("kubectl get jobs exited %d", exit)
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
	if err := json.Unmarshal([]byte(out), &list); err != nil || list.Items == nil {
		return errors.New("the kubectl get jobs answer is not a Job list")
	}
	newest, newestAt := -1, time.Time{}
	for i, j := range list.Items {
		if !strings.HasPrefix(j.Metadata.Name, peopleEaterFunnelJobPrefix) {
			continue
		}
		at, err := time.Parse(time.RFC3339, j.Metadata.CreationTimestamp)
		if err != nil {
			return errors.New("a people-eater funnel Job has an unreadable creationTimestamp")
		}
		if newest < 0 || at.After(newestAt) {
			newest, newestAt = i, at
		}
	}
	if newest < 0 {
		return nil
	}
	failed, complete := false, false
	for _, c := range list.Items[newest].Status.Conditions {
		if c.Status == "True" {
			failed, complete = failed || c.Type == "Failed", complete || c.Type == "Complete"
		}
	}
	if failed {
		if err := d.escalateAlertCtx(ctx, alertKeyPeopleEaterFunnelJob, peopleEaterPatrol, fmt.Sprintf("the newest weekly funnel Job %s ended Failed", list.Items[newest].Metadata.Name)); err != nil {
			return fmt.Errorf("filing the %s alert: %w", alertKeyPeopleEaterFunnelJob, err)
		}
		return nil
	}
	if complete {
		if err := d.clearAlertsCtx(ctx, fmt.Sprintf("the newest weekly funnel Job %s completed", list.Items[newest].Metadata.Name), alertKeyPeopleEaterFunnelJob); err != nil {
			return fmt.Errorf("clearing the %s alert: %w", alertKeyPeopleEaterFunnelJob, err)
		}
	}
	return nil
}
