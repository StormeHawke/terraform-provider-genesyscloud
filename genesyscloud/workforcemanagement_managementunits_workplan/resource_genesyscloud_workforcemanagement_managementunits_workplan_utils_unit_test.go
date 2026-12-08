package workforcemanagement_managementunits_workplan

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/mypurecloud/platform-client-sdk-go/v200/platformclientv2"
	"github.com/mypurecloud/terraform-provider-genesyscloud/genesyscloud/util/wfm"
)

func TestUnitSplitWorkPlanTerraformId(t *testing.T) {
	managementUnitId, workPlanId := SplitWorkPlanTerraformId("mu-1/plan-2")
	if managementUnitId != "mu-1" || workPlanId != "plan-2" {
		t.Errorf("expected mu-1 and plan-2, got %s and %s", managementUnitId, workPlanId)
	}
}

func TestUnitModifyActivityCodeIdStateValue(t *testing.T) {
	if got := wfm.ModifyActivityCodeIdStateValue("bu-1/code-2"); got != "code-2" {
		t.Errorf("expected code-2, got %s", got)
	}
}

func hasField(sdkType interface{}, key string) bool {
	return reflect.ValueOf(sdkType).Elem().FieldByName(snakeToPascal(key)).IsValid()
}

// Every attribute that is copied by name must exist on every sdk type it is copied to, or it would be silently dropped
func TestUnitScalarKeysExistOnTheSdkTypes(t *testing.T) {
	checks := []struct {
		keys     []string
		sdkTypes []interface{}
	}{
		{workPlanScalarKeys, []interface{}{&platformclientv2.Createworkplan{}, &platformclientv2.Workplan{}}},
		{shiftScalarKeys, []interface{}{&platformclientv2.Createworkplanshift{}, &platformclientv2.Workplanshift{}}},
		{activityScalarKeys, []interface{}{&platformclientv2.Createworkplanactivity{}, &platformclientv2.Workplanactivity{}}},
		{planningPeriodConstraintKeys, []interface{}{&platformclientv2.Planningperiodshiftconstraints{}}},
	}
	for _, check := range checks {
		for _, key := range check.keys {
			for _, sdkType := range check.sdkTypes {
				if !hasField(sdkType, key) {
					t.Errorf("%T has no field for attribute %q", sdkType, key)
				}
			}
		}
	}
}

// Every attribute of the schema must be handled, so adding an attribute without wiring it up fails here
func TestUnitEverySchemaAttributeIsHandled(t *testing.T) {
	covered := func(keys []string, special ...string) map[string]bool {
		set := map[string]bool{}
		for _, key := range append(append([]string{}, keys...), special...) {
			set[key] = true
		}
		return set
	}
	checks := map[string]struct {
		attributes map[string]*schema.Schema
		handled    map[string]bool
	}{
		"work plan": {ResourceWorkPlan().Schema, covered(workPlanScalarKeys, "management_unit_id", "optional_days", "shift_start_variances", "shifts", "agent_ids")},
		"shift":     {shiftResource.Schema, covered(shiftScalarKeys, "id", "days", "planning_period_constraints", "activities")},
		"activity":  {activityResource.Schema, covered(activityScalarKeys)},
	}
	for name, check := range checks {
		for key := range check.attributes {
			if !check.handled[key] {
				t.Errorf("%s attribute %q is not handled by the request and read code", name, key)
			}
		}
		for key := range check.handled {
			if _, exists := check.attributes[key]; !exists && name != "work plan" {
				t.Errorf("%s handles %q, which is not in the schema", name, key)
			}
		}
	}
}

func TestUnitAssignScalarsOnlySetsConfiguredValues(t *testing.T) {
	config := cty.ObjectVal(map[string]cty.Value{
		"name":                        cty.StringVal("Plan"),
		"enabled":                     cty.False,
		"maximum_days":                cty.NumberIntVal(5),
		"weekly_exact_paid_minutes":   cty.NullVal(cty.Number),
		"shift_start_variance_period": cty.StringVal("Weekly"),
	})
	request := &platformclientv2.Createworkplan{}
	assignScalars(request, config, workPlanScalarKeys)

	if request.Name == nil || *request.Name != "Plan" || request.MaximumDays == nil || *request.MaximumDays != 5 {
		t.Errorf("expected the configured values, got %+v", request)
	}
	if request.Enabled == nil || *request.Enabled {
		t.Error("an explicit false must be sent")
	}
	if request.WeeklyExactPaidMinutes != nil || request.MaximumConsecutiveWorkingDays != nil {
		t.Error("values that were not configured must not be sent")
	}
}

// shift builds a shift as the api returns it, which always has a list of activities
func shift(name string, id string, activities ...platformclientv2.Workplanactivity) platformclientv2.Workplanshift {
	result := platformclientv2.Workplanshift{Name: platformclientv2.String(name)}
	if id != "" {
		result.Id = platformclientv2.String(id)
	}
	if activities == nil {
		activities = []platformclientv2.Workplanactivity{}
	}
	result.Activities = &activities
	return result
}

func activity(id string, code string, length int) platformclientv2.Workplanactivity {
	result := platformclientv2.Workplanactivity{ActivityCodeId: platformclientv2.String(code), LengthMinutes: platformclientv2.Int(length)}
	if id != "" {
		result.Id = platformclientv2.String(id)
	}
	return result
}

func TestUnitBuildShiftUpdatesMatchesByPreviousIdAndAddsAndDeletes(t *testing.T) {
	existing := []platformclientv2.Workplanshift{shift("Early", "0"), shift("Late", "1"), shift("Old", "2")}
	// the shifts in the order of the last applied configuration: Early, Late
	previousIds := []string{"0", "1"}
	configured := []platformclientv2.Workplanshift{shift("Early renamed", ""), shift("Late", ""), shift("New", "")}

	updates := buildShiftUpdates(existing, configured, previousIds)

	var edited, added []platformclientv2.Workplanshift
	var deleted []string
	for _, update := range updates {
		switch {
		case update.Delete != nil && *update.Delete:
			deleted = append(deleted, *update.Id)
		case update.Id != nil:
			edited = append(edited, update)
		default:
			added = append(added, update)
		}
	}
	if len(edited) != 2 || *edited[0].Id != "0" || *edited[0].Name != "Early renamed" || *edited[1].Id != "1" {
		t.Errorf("expected the first two shifts to be edited in place by id, got %+v", edited)
	}
	if len(added) != 1 || *added[0].Name != "New" {
		t.Errorf("expected the shift beyond the previous ones to be added without an id, got %+v", added)
	}
	if !reflect.DeepEqual(deleted, []string{"2"}) {
		t.Errorf("expected the shift that is not matched to be deleted, got %v", deleted)
	}
}

func TestUnitBuildShiftUpdatesToleratesShiftsWithTheSameName(t *testing.T) {
	// every field except the id can be identical, and that must not matter
	existing := []platformclientv2.Workplanshift{shift("Day", "10"), shift("Day", "11")}
	configured := []platformclientv2.Workplanshift{shift("Day", ""), shift("Day", "")}

	updates := buildShiftUpdates(existing, configured, []string{"10", "11"})
	if len(updates) != 2 || *updates[0].Id != "10" || *updates[1].Id != "11" {
		t.Errorf("expected both shifts to be edited by their own id, got %+v", updates)
	}
}

func TestUnitBuildShiftUpdatesAddsAShiftWhoseIdIsGone(t *testing.T) {
	existing := []platformclientv2.Workplanshift{shift("Other", "7")}
	updates := buildShiftUpdates(existing, []platformclientv2.Workplanshift{shift("Day", "")}, []string{"3"})

	if len(updates) != 2 || updates[0].Id != nil || !*updates[1].Delete {
		t.Errorf("expected the configured shift to be added and the unmatched existing one deleted, got %+v", updates)
	}
}

func TestUnitBuildShiftUpdatesLeavesActivitiesAloneWhenTheyMatch(t *testing.T) {
	existing := []platformclientv2.Workplanshift{shift("Day", "0", activity("a", "break", 15), activity("b", "meal", 30))}
	// configured in a different order than they are stored, and without the values the api filled in
	configured := []platformclientv2.Workplanshift{shift("Day", "", activity("", "meal", 30), activity("", "break", 15))}

	updates := buildShiftUpdates(existing, configured, []string{"0"})
	if len(updates) != 1 || updates[0].Activities != nil {
		t.Errorf("activities that already match must not be sent, got %+v", updates[0].Activities)
	}
}

func TestUnitBuildShiftUpdatesReplacesActivitiesThatDiffer(t *testing.T) {
	existing := []platformclientv2.Workplanshift{shift("Day", "0", activity("a", "break", 15))}
	configured := []platformclientv2.Workplanshift{shift("Day", "", activity("", "break", 20))}

	updates := buildShiftUpdates(existing, configured, []string{"0"})
	activities := *updates[0].Activities
	if len(activities) != 2 || activities[0].Delete == nil || !*activities[0].Delete || *activities[0].Id != "a" {
		t.Errorf("expected the existing activity to be deleted first, got %+v", activities)
	}
	if activities[1].Id != nil || *activities[1].LengthMinutes != 20 {
		t.Errorf("expected the configured activity to be added without an id, got %+v", activities[1])
	}
}

func TestUnitBuildShiftUpdatesClearsActivitiesWhenConfiguredEmpty(t *testing.T) {
	existing := []platformclientv2.Workplanshift{shift("Day", "0", activity("a", "break", 15))}
	configured := []platformclientv2.Workplanshift{shift("Day", "")}
	empty := []platformclientv2.Workplanactivity{}
	configured[0].Activities = &empty

	updates := buildShiftUpdates(existing, configured, []string{"0"})
	if updates[0].Activities == nil || len(*updates[0].Activities) != 1 || !*(*updates[0].Activities)[0].Delete {
		t.Errorf("expected the only activity to be deleted, got %+v", updates[0].Activities)
	}
}

func TestUnitBuildAgentUpdates(t *testing.T) {
	updates := buildAgentUpdates([]string{"a", "b"}, []string{"b", "c"})
	if len(updates) != 2 || *updates[0].Id != "c" || updates[0].Delete != nil || *updates[1].Id != "a" || !*updates[1].Delete {
		t.Errorf("expected c assigned and a unassigned, got %+v", updates)
	}
	if got := buildAgentUpdates([]string{"a"}, []string{"a"}); len(got) != 0 {
		t.Errorf("expected no updates when the agents already match, got %+v", got)
	}
}

func TestUnitBuildUpdateWorkPlanRequestLeavesUnconfiguredPartsAlone(t *testing.T) {
	current := &platformclientv2.Workplan{
		Shifts:   &[]platformclientv2.Workplanshift{shift("Day", "0")},
		Agents:   &[]platformclientv2.Deletableuserreference{{Id: platformclientv2.String("a")}},
		Metadata: &platformclientv2.Wfmversionedentitymetadata{Version: platformclientv2.Int(7)},
	}
	config := cty.ObjectVal(map[string]cty.Value{
		"name":      cty.StringVal("Renamed"),
		"shifts":    cty.NullVal(cty.DynamicPseudoType),
		"agent_ids": cty.NullVal(cty.DynamicPseudoType),
	})

	request := buildUpdateWorkPlanRequest(config, current, nil)
	if request.Shifts != nil || request.Agents != nil {
		t.Errorf("shifts and agents that are not configured must not be sent, got %+v %+v", request.Shifts, request.Agents)
	}
	if *request.Name != "Renamed" || request.Metadata == nil || *request.Metadata.Version != 7 {
		t.Errorf("expected the name and the current version, got %+v", request)
	}
}

func TestUnitBuildCreateWorkPlanRequestConvertsShifts(t *testing.T) {
	config := cty.ObjectVal(map[string]cty.Value{
		"name": cty.StringVal("Plan"),
		"shifts": cty.ListVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{
			"name": cty.StringVal("Day"),
			"days": cty.SetVal([]cty.Value{cty.StringVal("Monday"), cty.StringVal("Tuesday")}),
			"planning_period_constraints": cty.ListVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{
				"enabled": cty.True, "minimum_count": cty.NumberIntVal(2),
			})}),
			"activities": cty.ListVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{
				"activity_code_id": cty.StringVal("bu-1/break-code"),
				"length_minutes":   cty.NumberIntVal(15),
			})}),
		})}),
		"agent_ids": cty.SetVal([]cty.Value{cty.StringVal("agent-1")}),
	})

	request := buildCreateWorkPlanRequest(config)
	created := (*request.Shifts)[0]
	if *created.Name != "Day" || len(*created.Days.Values) != 2 {
		t.Errorf("unexpected shift %+v", created)
	}
	if *created.PlanningPeriodConstraints.MinimumCount != 2 {
		t.Errorf("unexpected planning period constraints %+v", created.PlanningPeriodConstraints)
	}
	if code := *(*created.Activities)[0].ActivityCodeId; code != "break-code" {
		t.Errorf("expected the business unit prefix to be stripped from the activity code id, got %s", code)
	}
	if len(*request.Agents) != 1 || *(*request.Agents)[0].Id != "agent-1" {
		t.Errorf("unexpected agents %+v", request.Agents)
	}
}

func shiftNamesAndIds(flattened []interface{}) []string {
	var result []string
	for _, item := range flattened {
		shiftMap := item.(map[string]interface{})
		result = append(result, shiftMap["name"].(string)+":"+shiftMap["id"].(string))
	}
	return result
}

func TestUnitFlattenShiftsKeepsThePreviousOrderByIdEvenWithTheSameName(t *testing.T) {
	api := []platformclientv2.Workplanshift{shift("Day", "10"), shift("Day", "11"), shift("Night", "12"), shift("Brand new", "13")}
	prior := []interface{}{
		map[string]interface{}{"id": "12", "name": "Night"},
		map[string]interface{}{"id": "11", "name": "Day"},
		map[string]interface{}{"id": "10", "name": "Day"},
	}

	got := shiftNamesAndIds(flattenShifts(&api, prior))
	if !reflect.DeepEqual(got, []string{"Night:12", "Day:11", "Day:10", "Brand new:13"}) {
		t.Errorf("expected the previous order followed by new shifts, got %v", got)
	}
}

func TestUnitFlattenShiftsFindsAShiftThatHasNoIdYetByName(t *testing.T) {
	// right after a create the previous shifts are the configured ones, which have no id
	api := []platformclientv2.Workplanshift{shift("Alpha", "0"), shift("Zulu", "1")}
	prior := []interface{}{
		map[string]interface{}{"id": "", "name": "Zulu"},
		map[string]interface{}{"id": "", "name": "Alpha"},
	}

	got := shiftNamesAndIds(flattenShifts(&api, prior))
	if !reflect.DeepEqual(got, []string{"Zulu:1", "Alpha:0"}) {
		t.Errorf("expected the configured order, got %v", got)
	}
}

func TestUnitFlattenShiftsTellsShiftsWithTheSameNameApartByTheirValues(t *testing.T) {
	// right after a create, with the server returning the two shifts in the opposite order to the configuration
	early := shift("Day", "20")
	early.ExactStartTimeMinutesFromMidnight = platformclientv2.Int(480)
	late := shift("Day", "21")
	late.ExactStartTimeMinutesFromMidnight = platformclientv2.Int(900)
	api := []platformclientv2.Workplanshift{early, late}
	prior := []interface{}{
		map[string]interface{}{"id": "", "name": "Day", "exact_start_time_minutes_from_midnight": 900},
		map[string]interface{}{"id": "", "name": "Day", "exact_start_time_minutes_from_midnight": 480},
	}

	got := shiftNamesAndIds(flattenShifts(&api, prior))
	if !reflect.DeepEqual(got, []string{"Day:21", "Day:20"}) {
		t.Errorf("expected each configured shift to get the id of the shift with its values, got %v", got)
	}
}

func TestUnitFlattenShiftsSortsByIdWithoutPriorState(t *testing.T) {
	api := []platformclientv2.Workplanshift{shift("Zulu", "10"), shift("Alpha", "9"), shift("Mike", "100")}

	got := shiftNamesAndIds(flattenShifts(&api, nil))
	if !reflect.DeepEqual(got, []string{"Alpha:9", "Zulu:10", "Mike:100"}) {
		t.Errorf("expected the shifts by numeric id when importing, got %v", got)
	}
}

func TestUnitFlattenActivitiesKeepsThePreviousOrder(t *testing.T) {
	api := []platformclientv2.Workplanactivity{activity("1", "meal", 30), activity("2", "break", 15)}
	prior := []map[string]interface{}{
		{"activity_code_id": "break", "description": "", "length_minutes": 15},
		{"activity_code_id": "meal", "description": "", "length_minutes": 30},
	}

	flattened := flattenActivities(&api, prior)
	if flattened[0].(map[string]interface{})["activity_code_id"] != "break" {
		t.Errorf("expected break first, got %+v", flattened)
	}
}

func stubProxy() (*workPlanProxy, *[]string) {
	calls := &[]string{}
	return &workPlanProxy{}, calls
}

func TestUnitDeleteUnassignsAgentsBeforeDeleting(t *testing.T) {
	var order []string
	var patched *platformclientv2.Workplan
	proxy, _ := stubProxy()
	proxy.getWorkPlanByIdAttr = func(ctx context.Context, p *workPlanProxy, managementUnitId string, workPlanId string) (*platformclientv2.Workplan, *platformclientv2.APIResponse, error) {
		return &platformclientv2.Workplan{
			Shifts:   &[]platformclientv2.Workplanshift{},
			Agents:   &[]platformclientv2.Deletableuserreference{{Id: platformclientv2.String("a")}, {Id: platformclientv2.String("b")}},
			Metadata: &platformclientv2.Wfmversionedentitymetadata{Version: platformclientv2.Int(4)},
		}, nil, nil
	}
	proxy.updateWorkPlanAttr = func(ctx context.Context, p *workPlanProxy, managementUnitId string, workPlanId string, workPlan *platformclientv2.Workplan) (*platformclientv2.Workplan, *platformclientv2.APIResponse, error) {
		order = append(order, "unassign")
		patched = workPlan
		return nil, nil, nil
	}
	proxy.deleteWorkPlanAttr = func(ctx context.Context, p *workPlanProxy, managementUnitId string, workPlanId string) (*platformclientv2.APIResponse, error) {
		order = append(order, "delete")
		return nil, nil
	}

	if diagErr := deleteWorkPlanAndUnassignAgents(context.Background(), proxy, "mu", "plan"); diagErr != nil {
		t.Fatalf("unexpected error: %v", diagErr)
	}
	if !reflect.DeepEqual(order, []string{"unassign", "delete"}) {
		t.Errorf("expected the agents to be unassigned before the delete, got %v", order)
	}
	if len(*patched.Agents) != 2 || !*(*patched.Agents)[0].Delete || *patched.Metadata.Version != 4 {
		t.Errorf("expected both agents to be unassigned with the current version, got %+v", patched)
	}
}

func TestUnitDeleteSkipsUnassigningWhenThereAreNoAgents(t *testing.T) {
	updated := false
	deleted := false
	proxy, _ := stubProxy()
	proxy.getWorkPlanByIdAttr = func(ctx context.Context, p *workPlanProxy, managementUnitId string, workPlanId string) (*platformclientv2.Workplan, *platformclientv2.APIResponse, error) {
		return &platformclientv2.Workplan{Shifts: &[]platformclientv2.Workplanshift{}, Agents: &[]platformclientv2.Deletableuserreference{}}, nil, nil
	}
	proxy.updateWorkPlanAttr = func(ctx context.Context, p *workPlanProxy, managementUnitId string, workPlanId string, workPlan *platformclientv2.Workplan) (*platformclientv2.Workplan, *platformclientv2.APIResponse, error) {
		updated = true
		return nil, nil, nil
	}
	proxy.deleteWorkPlanAttr = func(ctx context.Context, p *workPlanProxy, managementUnitId string, workPlanId string) (*platformclientv2.APIResponse, error) {
		deleted = true
		return nil, nil
	}

	if diagErr := deleteWorkPlanAndUnassignAgents(context.Background(), proxy, "mu", "plan"); diagErr != nil {
		t.Fatalf("unexpected error: %v", diagErr)
	}
	if updated || !deleted {
		t.Errorf("expected only the delete, got update %v delete %v", updated, deleted)
	}
}

func TestUnitDeleteTreatsAMissingWorkPlanAsDeleted(t *testing.T) {
	proxy, _ := stubProxy()
	proxy.getWorkPlanByIdAttr = func(ctx context.Context, p *workPlanProxy, managementUnitId string, workPlanId string) (*platformclientv2.Workplan, *platformclientv2.APIResponse, error) {
		return nil, &platformclientv2.APIResponse{StatusCode: http.StatusNotFound}, fmt.Errorf("not found")
	}
	if diagErr := deleteWorkPlanAndUnassignAgents(context.Background(), proxy, "mu", "plan"); diagErr != nil {
		t.Errorf("a work plan that is already gone must not fail the delete, got %v", diagErr)
	}
}
