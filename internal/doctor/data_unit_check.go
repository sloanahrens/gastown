package doctor

import (
	"fmt"
	"strings"
)

// DataUnitCheckName is the name 'gt doctor --check' takes for DataUnitCheck.
const DataUnitCheckName = "data-unit"

// DataUnitPsFormat is the docker compose ps template the check reads the unit's
// services with: one line per service, its name, state and health. The compose
// unit's status command prints the same template.
const DataUnitPsFormat = "{{.Service}} {{.State}} {{.Health}}"

// The data compose unit (deploy/data/docker-compose.yml, project gt-data) runs
// Dolt. The service name below is the one that file fixes; a change to it is a
// change here.
const dataUnitDoltService = "dolt"

// DataUnitCheck reports whether the data compose unit's Dolt service is running and
// healthy. It is one rung: the unit's status is read, then the Dolt service's state
// and health in it.
//
// The check is opt-in by name: it runs only when 'gt doctor --check data-unit'
// names it. Otherwise it reports SKIPPED with the reason and never fails; that
// SKIPPED line is intended, and a default 'gt doctor' run lists it. It reads,
// never writes: no start, stop or repair.
type DataUnitCheck struct {
	BaseCheck

	// named reports whether --check named this check.
	named bool

	// ps returns the unit's services in DataUnitPsFormat, for the town. Nil is
	// refused when the check is named: a check that cannot read the unit must
	// not pass.
	ps func(townRoot string) ([]byte, error)
}

// NewDataUnitCheck creates the data compose unit check. named is whether
// --check named it; ps reads the unit's services.
func NewDataUnitCheck(named bool, ps func(townRoot string) ([]byte, error)) *DataUnitCheck {
	return &DataUnitCheck{
		BaseCheck: BaseCheck{
			CheckName:        DataUnitCheckName,
			CheckDescription: "Check the data compose unit: the Dolt service running and healthy",
			CheckCategory:    CategoryInfrastructure,
		},
		named: named,
		ps:    ps,
	}
}

// Run reads the compose unit's services and checks the Dolt service's rung.
func (c *DataUnitCheck) Run(ctx *CheckContext) *CheckResult {
	res := &CheckResult{Name: c.Name(), Category: c.Category()}
	if !c.named {
		res.Status = StatusSkipped
		res.Message = "not selected: name it with --check data-unit"
		return res
	}
	if c.ps == nil {
		res.Status = StatusError
		res.Message = "the compose unit's status is not wired, so the data unit check cannot read it"
		return res
	}

	out, err := c.ps(ctx.TownRoot)
	if err != nil {
		res.Status = StatusError
		res.Message = fmt.Sprintf("data unit rung unit failed: %v", err)
		return res
	}
	if err := dataUnitServiceHealthy(out, dataUnitDoltService); err != nil {
		res.Status = StatusError
		res.Message = fmt.Sprintf("data unit rung %s failed: %v", dataUnitDoltService, err)
		return res
	}

	res.Status = StatusOK
	res.Message = "the data compose unit is healthy: Dolt is up"
	res.Details = []string{fmt.Sprintf("service %s is running and healthy", dataUnitDoltService)}
	return res
}

// dataUnitServiceHealthy is nil when service is listed once in out, running, and
// its health check reports healthy. out is DataUnitPsFormat's lines. Each other
// case is an error that names the service and what it is: missing, listed twice,
// not running, or not healthy. A service with no health check reads as "none".
func dataUnitServiceHealthy(out []byte, service string) error {
	var fields []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != service {
			continue
		}
		if fields != nil {
			return fmt.Errorf("service %s is listed more than once", service)
		}
		fields = f
	}
	if fields == nil {
		return fmt.Errorf("service %s is not in the compose unit", service)
	}
	if len(fields) < 2 {
		return fmt.Errorf("service %s reports no state", service)
	}
	if fields[1] != "running" {
		return fmt.Errorf("service %s is %s, not running", service, fields[1])
	}
	health := "none"
	if len(fields) > 2 {
		health = fields[2]
	}
	if health != "healthy" {
		return fmt.Errorf("service %s is running but its health is %s, not healthy", service, health)
	}
	return nil
}
