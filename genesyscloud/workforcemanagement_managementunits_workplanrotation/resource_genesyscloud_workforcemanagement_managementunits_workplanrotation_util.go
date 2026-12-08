package workforcemanagement_managementunits_workplanrotation

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/mypurecloud/platform-client-sdk-go/v200/platformclientv2"
	resourceExporter "github.com/mypurecloud/terraform-provider-genesyscloud/genesyscloud/resource_exporter"
	"github.com/mypurecloud/terraform-provider-genesyscloud/genesyscloud/util/wfm"
)

// SplitWorkPlanRotationTerraformId splits the resource id, which is in the form
// <managementUnitId>/<workPlanRotationId>, into the managementUnitId and workPlanRotationId
func SplitWorkPlanRotationTerraformId(id string) (managementUnitId string, rotationId string) {
	parts := strings.SplitN(id, "/", 2)
	if len(parts) != 2 {
		return id, ""
	}
	return parts[0], parts[1]
}

// ModifyWorkPlanIdStateValue strips the management unit from a work plan id before it is saved in state.
// The work plan resource id is <managementUnitId>/<workPlanId>, but the rotation api only returns the work plan id,
// so saving the composite value would cause a non-empty plan.
func ModifyWorkPlanIdStateValue(id interface{}) string {
	workPlanId := id.(string)
	if i := strings.LastIndex(workPlanId, "/"); i >= 0 {
		return workPlanId[i+1:]
	}
	return workPlanId
}

// WorkPlanArrayRefResolver resolves bare work plan ids to Terraform references by searching the work plan exporter's resource map for a
// composite key ending with "/<workPlanId>".
func WorkPlanArrayRefResolver(attrName string) func(configMap map[string]interface{}, exporters map[string]*resourceExporter.ResourceExporter, resourceLabel string) error {
	return func(configMap map[string]interface{}, exporters map[string]*resourceExporter.ResourceExporter, resourceLabel string) error {
		ids, ok := configMap[attrName].([]interface{})
		if !ok || len(ids) == 0 {
			return nil
		}
		exporter := exporters[workPlanResourceType]
		if exporter == nil || exporter.SanitizedResourceMap == nil {
			return nil
		}

		resolved := make([]interface{}, 0, len(ids))
		for _, item := range ids {
			workPlanId, ok := item.(string)
			if !ok || workPlanId == "" || strings.HasPrefix(workPlanId, "${") {
				resolved = append(resolved, item)
				continue
			}
			reference := workPlanId
			suffix := "/" + workPlanId
			for compositeId, meta := range exporter.SanitizedResourceMap {
				if strings.HasSuffix(compositeId, suffix) && meta != nil && meta.BlockLabel != "" {
					reference = fmt.Sprintf("${%s.%s.id}", workPlanResourceType, meta.BlockLabel)
					break
				}
			}
			resolved = append(resolved, reference)
		}
		configMap[attrName] = resolved
		return nil
	}
}

/*
Requests only contain the values that are in the configuration, so they are built from the raw configuration instead of the merged resource data.
*/

var nullValue = cty.NullVal(cty.DynamicPseudoType)

// rotationAgent is an agent as it is configured, or as it is returned by Genesys Cloud
type rotationAgent struct {
	userId   string
	start    *time.Time
	end      *time.Time
	position *int
}

func readAgents(config cty.Value) *[]rotationAgent {
	attr := wfm.AttrOf(config, "agents")
	if !wfm.IsPresent(attr) {
		return nil
	}
	agents := make([]rotationAgent, 0, attr.LengthInt())
	for _, element := range attr.AsValueSlice() {
		userId := wfm.StringOf(element, "user_id")
		if userId == nil {
			continue
		}
		agents = append(agents, rotationAgent{userId: *userId, start: wfm.DateOf(element, "start_date"), end: wfm.DateOf(element, "end_date"), position: wfm.IntOf(element, "position")})
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i].userId < agents[j].userId })
	return &agents
}

func readWorkPlanIds(config cty.Value) *[]string {
	attr := wfm.AttrOf(config, "work_plan_ids")
	if !wfm.IsPresent(attr) {
		return nil
	}
	ids := make([]string, 0, attr.LengthInt())
	for _, element := range attr.AsValueSlice() {
		if wfm.IsPresent(element) {
			ids = append(ids, ModifyWorkPlanIdStateValue(element.AsString()))
		}
	}
	return &ids
}

// buildDateRange returns the configured date range. It always has both ends, because Genesys Cloud replaces the whole range
// and a missing end means open ended.
func buildDateRange(config cty.Value) *platformclientv2.Daterangewithoptionalend {
	start := wfm.DateOf(config, "start_date")
	if start == nil {
		return nil
	}
	return &platformclientv2.Daterangewithoptionalend{StartBusinessUnitDate: start, EndBusinessUnitDate: wfm.DateOf(config, "end_date")}
}

func agentDateRange(agent rotationAgent) *platformclientv2.Daterangewithoptionalend {
	return &platformclientv2.Daterangewithoptionalend{StartBusinessUnitDate: agent.start, EndBusinessUnitDate: agent.end}
}

func buildAddRequest(config cty.Value) *platformclientv2.Addworkplanrotationrequest {
	request := &platformclientv2.Addworkplanrotationrequest{
		Name:      wfm.StringOf(config, "name"),
		DateRange: buildDateRange(config),
	}
	if workPlanIds := readWorkPlanIds(config); workPlanIds != nil {
		request.Pattern = &platformclientv2.Workplanpatternrequest{WorkPlanIds: workPlanIds}
	}
	if agents := readAgents(config); agents != nil {
		added := make([]platformclientv2.Addworkplanrotationagentrequest, 0, len(*agents))
		for _, agent := range *agents {
			added = append(added, platformclientv2.Addworkplanrotationagentrequest{UserId: platformclientv2.String(agent.userId), DateRange: agentDateRange(agent), Position: agent.position})
		}
		request.Agents = &added
	}
	return request
}

func sameDate(a *time.Time, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Format(wfm.DateLayout) == b.Format(wfm.DateLayout)
}

// buildAgentUpdates returns the agents to add, the agents whose date range or position changed, and the agents to remove
func buildAgentUpdates(current []platformclientv2.Workplanrotationagentresponse, configured []rotationAgent) []platformclientv2.Updateworkplanrotationagentrequest {
	currentByUser := make(map[string]platformclientv2.Workplanrotationagentresponse, len(current))
	for _, agent := range current {
		currentByUser[*agent.User.Id] = agent
	}

	var updates []platformclientv2.Updateworkplanrotationagentrequest
	configuredUsers := make(map[string]bool, len(configured))
	for _, agent := range configured {
		configuredUsers[agent.userId] = true
		existing, found := currentByUser[agent.userId]
		if found && sameDate(existing.DateRange.StartBusinessUnitDate, agent.start) && sameDate(existing.DateRange.EndBusinessUnitDate, agent.end) &&
			agent.position != nil && *existing.Position == *agent.position {
			continue
		}
		updates = append(updates, platformclientv2.Updateworkplanrotationagentrequest{UserId: platformclientv2.String(agent.userId), DateRange: agentDateRange(agent), Position: agent.position})
	}

	var removed []string
	for userId := range currentByUser {
		if !configuredUsers[userId] {
			removed = append(removed, userId)
		}
	}
	sort.Strings(removed)
	for _, userId := range removed {
		updates = append(updates, platformclientv2.Updateworkplanrotationagentrequest{UserId: platformclientv2.String(userId), Delete: platformclientv2.Bool(true)})
	}
	return updates
}

// buildUpdateRequest builds the patch for a work plan rotation from the configuration and its current state.
// Attributes that are not configured are left out, so the work plan rotation keeps their current values.
func buildUpdateRequest(config cty.Value, current *platformclientv2.Workplanrotationresponse) *platformclientv2.Updateworkplanrotationrequest {
	request := &platformclientv2.Updateworkplanrotationrequest{
		Name:      wfm.StringOf(config, "name"),
		Enabled:   wfm.BoolOf(config, "enabled"),
		DateRange: buildDateRange(config),
	}
	if workPlanIds := readWorkPlanIds(config); workPlanIds != nil {
		request.Pattern = &platformclientv2.Workplanpatternrequest{WorkPlanIds: workPlanIds}
	}
	if configured := readAgents(config); configured != nil {
		if updates := buildAgentUpdates(*current.Agents, *configured); len(updates) > 0 {
			request.Agents = &updates
		}
	}
	// The version of the work plan rotation is sent for optimistic locking
	if current.Metadata.Version != nil {
		request.Metadata = &platformclientv2.Wfmversionedentitymetadata{Version: current.Metadata.Version}
	}
	return request
}

func flattenAgents(agents *[]platformclientv2.Workplanrotationagentresponse) *schema.Set {
	flattened := make([]interface{}, 0)
	for _, agent := range *agents {
		entry := map[string]interface{}{
			"user_id":    *agent.User.Id,
			"start_date": agent.DateRange.StartBusinessUnitDate.Format(wfm.DateLayout),
			"position":   *agent.Position,
		}
		// Only the end of the date range is nullable
		if agent.DateRange.EndBusinessUnitDate != nil {
			entry["end_date"] = agent.DateRange.EndBusinessUnitDate.Format(wfm.DateLayout)
		}
		flattened = append(flattened, entry)
	}
	return schema.NewSet(schema.HashResource(rotationAgentResource), flattened)
}

func flattenWorkPlanIds(pattern *platformclientv2.Workplanpatternresponse) []interface{} {
	ids := make([]interface{}, 0)
	for _, workPlan := range *pattern.WorkPlans {
		ids = append(ids, *workPlan.Id)
	}
	return ids
}

// validateNotCreatedDisabled rejects a work plan rotation that is created disabled. Genesys Cloud always creates a work plan rotation enabled,
// and a disabled one skips validation that an enabled one has to pass, so a rotation that is created and then disabled in a second request
// could be rejected for something that would have been accepted disabled. A rotation can be disabled by a later update.
func validateNotCreatedDisabled(_ context.Context, diff *schema.ResourceDiff, _ interface{}) error {
	return checkNotCreatedDisabled(diff.Id() == "", diff.GetRawConfig())
}

// checkNotCreatedDisabled fails when a work plan rotation that does not exist yet is configured with enabled set to false
func checkNotCreatedDisabled(creating bool, config cty.Value) error {
	if !creating {
		return nil
	}
	if enabled := wfm.BoolOf(config, "enabled"); enabled != nil && !*enabled {
		return fmt.Errorf("a work plan rotation cannot be created disabled, because Genesys Cloud always creates it enabled: create it enabled and set enabled to false in a later apply")
	}
	return nil
}

// validateUniqueAgents rejects a configuration that lists an agent more than once, because agents are matched by user id
func validateUniqueAgents(_ context.Context, diff *schema.ResourceDiff, _ interface{}) error {
	if !diff.NewValueKnown("agents") {
		return nil
	}
	agents, ok := diff.Get("agents").(*schema.Set)
	if !ok {
		return nil
	}
	seen := make(map[string]bool)
	for _, item := range agents.List() {
		entry, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		userId := fmt.Sprint(entry["user_id"])
		if seen[userId] {
			return fmt.Errorf("an agent can only be listed once in a work plan rotation, %q is listed more than once", userId)
		}
		seen[userId] = true
	}
	return nil
}

// GenerateWorkPlanRotationResource returns terraform config for a work plan rotation, used in tests
func GenerateWorkPlanRotationResource(resourceLabel string, managementUnitId string, name string, startDate string, workPlanIds string, attrs ...string) string {
	return fmt.Sprintf(`resource "%s" "%s" {
	management_unit_id = %s
	name               = "%s"
	start_date         = "%s"
	work_plan_ids      = %s
	%s
}
`, ResourceType, resourceLabel, managementUnitId, name, startDate, workPlanIds, strings.Join(attrs, "\n"))
}
