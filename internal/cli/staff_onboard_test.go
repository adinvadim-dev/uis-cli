package cli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// fakeDataAPI keeps employees and SIP lines in memory and records every write.
type fakeDataAPI struct {
	employees map[int64]map[string]interface{}
	lines     []map[string]interface{}
	writes    []string
	nextID    int64
}

func newFakeDataAPI() *fakeDataAPI {
	return &fakeDataAPI{employees: map[int64]map[string]interface{}{}, nextID: 900}
}

func (f *fakeDataAPI) call(method string, p map[string]interface{}) (json.RawMessage, error) {
	if !strings.HasPrefix(method, "get.") {
		f.writes = append(f.writes, method)
	}
	switch method {
	case "get.employees":
		filter := p["filter"].(map[string]interface{})
		rows := []interface{}{}
		for _, e := range f.employees {
			if (filter["field"] == "id" && e["id"] == filter["value"]) || (filter["field"] == "login" && e["login"] == filter["value"]) {
				rows = append(rows, e)
			}
		}
		return json.Marshal(map[string]interface{}{"data": rows})
	case "get.sip_lines":
		rows := []interface{}{}
		for _, l := range f.lines {
			if l["employee_id"] == p["filter"].(map[string]interface{})["value"] {
				rows = append(rows, l)
			}
		}
		return json.Marshal(map[string]interface{}{"data": rows})
	case "create.employees":
		id := f.nextID
		f.nextID++
		e := map[string]interface{}{"id": id, "login": p["email"], "full_name": p["last_name"], "phone_numbers": []interface{}{}, "operator": map[string]interface{}{}}
		f.apply(e, p)
		f.employees[id] = e
		return json.Marshal(map[string]interface{}{"data": map[string]interface{}{"id": id}})
	case "update.employees":
		f.apply(f.employees[p["id"].(int64)], p)
		return json.RawMessage(`{}`), nil
	case "create.sip_lines":
		id := p["employee_id"].(int64)
		f.lines = append(f.lines, map[string]interface{}{"id": int64(7000), "employee_id": id, "phone_number": "067000", "virtual_phone_number": p["virtual_phone_number"], "status": "active", "type": "in_out", "physical_state": "Не зарегистрирован"})
		e := f.employees[id]
		e["phone_numbers"] = append(e["phone_numbers"].([]interface{}), map[string]interface{}{"phone_number": "067000", "channels_count": 1, "dial_time": 60, "status": "active"})
		return json.RawMessage(`{"data":{"id":7000}}`), nil
	}
	return nil, errors.New("unexpected method " + method)
}

func (f *fakeDataAPI) apply(e map[string]interface{}, p map[string]interface{}) {
	for k, v := range p {
		switch k {
		case "id":
		case "groups":
			gs := []interface{}{}
			for _, id := range v.([]int64) {
				gs = append(gs, map[string]interface{}{"group_id": id})
			}
			e["groups"] = gs
		case "operator":
			op := v.(map[string]interface{})
			e["operator"] = map[string]interface{}{"operator_login": op["operator_login"]}
		default:
			e[k] = v
		}
	}
}

type fakeCabinet struct {
	active, enabled bool
	err             error
	enabledCalls    int
}

func (c *fakeCabinet) ClickToCall(int64) (bool, bool, error) { return c.active, c.enabled, c.err }
func (c *fakeCabinet) EnableClickToCall(int64) error {
	c.enabledCalls++
	c.enabled = true
	return nil
}

func fixedPassword() (string, error) { return "Pass1234word", nil }

func newOperatorInput() onboardInput {
	return onboardInput{LastName: "Иванова", FirstName: "Мария", Email: "op@example.test", DisplayName: "Иванова Мария", GroupIDs: []int64{632134}, VirtualNumber: "79680635104"}
}

func TestOnboardCreatesAFullSoftphoneOperator(t *testing.T) {
	api := newFakeDataAPI()
	cab := &fakeCabinet{active: true}
	res, err := runOnboard(newOperatorInput(), api.call, cab, fixedPassword)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"create_employee", "create_sip_line", "set_phone_params", "enable_click_to_call_auto_answer"}
	if strings.Join(res.Actions, ",") != strings.Join(want, ",") {
		t.Fatalf("actions = %v", res.Actions)
	}
	if !res.Ready || res.SoftphonePassword != "Pass1234word" || res.SoftphoneLogin != "op@example.test" || res.SIPLogin != "067000" {
		t.Fatalf("result = %+v", res)
	}
	e := api.employees[900]
	if e["call_recording"] != "all" || e["calls_available"] != true {
		t.Fatalf("call profile not applied: %v", e)
	}
	phones, _ := json.Marshal(e["phone_numbers"])
	if string(phones) != `[{"channels_count":2,"dial_time":30,"phone_number":"067000","status":"active"}]` {
		t.Fatalf("phones = %s", phones)
	}
}

func TestOnboardFailureAfterIssuingAPasswordPointsToReset(t *testing.T) {
	api := newFakeDataAPI()
	failing := func(method string, p map[string]interface{}) (json.RawMessage, error) {
		if method == "create.sip_lines" {
			return nil, exitf(9, "UIS rejected the SIP line")
		}
		return api.call(method, p)
	}
	_, err := runOnboard(newOperatorInput(), failing, &fakeCabinet{active: true}, fixedPassword)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 9 || !strings.Contains(exit.Msg, "--reset-password") {
		t.Fatalf("err = %v", err)
	}

	// An ambiguous create may have created the employee: same hint.
	fresh := newFakeDataAPI()
	ambiguous := func(method string, p map[string]interface{}) (json.RawMessage, error) {
		if method == "create.employees" {
			return nil, exitf(9, "outcome unknown")
		}
		return fresh.call(method, p)
	}
	_, err = runOnboard(newOperatorInput(), ambiguous, nil, fixedPassword)
	if !errors.As(err, &exit) || !strings.Contains(exit.Msg, "--reset-password") {
		t.Fatalf("ambiguous create err = %v", err)
	}

	// Without an issued password the original error stays as is.
	_, err = runOnboard(onboardInput{EmployeeID: 12345}, api.call, nil, fixedPassword)
	if err == nil || strings.Contains(err.Error(), "--reset-password") {
		t.Fatalf("err = %v", err)
	}
}

func TestOnboardResumeFindsTheEmployeeByLoginAndIssuesNoPassword(t *testing.T) {
	api := newFakeDataAPI()
	if _, err := runOnboard(onboardInput{LastName: "Иванова", Email: "op@example.test", GroupIDs: []int64{632134}, VirtualNumber: "79680635104"}, api.call, nil, fixedPassword); err != nil {
		t.Fatal(err)
	}
	api.writes = nil
	res, err := runOnboard(newOperatorInput(), api.call, nil, fixedPassword)
	if err != nil {
		t.Fatal(err)
	}
	if len(api.writes) != 0 || len(res.Actions) != 0 || res.SoftphonePassword != "" || !res.Ready {
		t.Fatalf("rerun wrote %v, result %+v", api.writes, res)
	}
}

func TestOnboardCompletesLegacyEmployeeKeepingGroupsAndPhones(t *testing.T) {
	api := newFakeDataAPI()
	api.employees[42] = map[string]interface{}{
		"id": int64(42), "login": "legacy@example.test", "full_name": "Петров Пётр",
		"groups":        []interface{}{map[string]interface{}{"group_id": 768814}},
		"phone_numbers": []interface{}{map[string]interface{}{"phone_number": "0596220", "channels_count": 1, "dial_time": 60, "status": "active"}, map[string]interface{}{"phone_number": "79001234567", "channels_count": 1, "dial_time": 20, "status": "inactive"}},
		"operator":      map[string]interface{}{},
	}
	api.lines = []map[string]interface{}{{"id": int64(5419977), "employee_id": int64(42), "phone_number": "0596220", "virtual_phone_number": "79615146236", "status": "active", "type": "in_out"}}
	res, err := runOnboard(onboardInput{EmployeeID: 42, GroupIDs: []int64{632134}}, api.call, nil, fixedPassword)
	if err != nil {
		t.Fatal(err)
	}
	groups, _ := json.Marshal(api.employees[42]["groups"])
	phones, _ := json.Marshal(api.employees[42]["phone_numbers"])
	if string(groups) != `[{"group_id":768814},{"group_id":632134}]` {
		t.Fatalf("groups = %s", groups)
	}
	if string(phones) != `[{"channels_count":2,"dial_time":30,"phone_number":"0596220","status":"active"},{"channels_count":1,"dial_time":20,"phone_number":"79001234567","status":"inactive"}]` {
		t.Fatalf("phones = %s", phones)
	}
	if res.SoftphoneLogin != "legacy@example.test" || res.SoftphonePassword == "" || !res.Ready {
		t.Fatalf("result = %+v", res)
	}
}

func TestOnboardCheckNeverWritesAndCabinetFailureIsAWarning(t *testing.T) {
	api := newFakeDataAPI()
	api.employees[42] = map[string]interface{}{"id": int64(42), "login": "x@example.test", "operator": map[string]interface{}{}}
	cab := &fakeCabinet{err: errors.New("down")}
	res, err := runOnboard(onboardInput{EmployeeID: 42, Check: true}, api.call, cab, fixedPassword)
	if err != nil {
		t.Fatal(err)
	}
	if len(api.writes) != 0 || cab.enabledCalls != 0 || res.Ready || len(res.Warnings) != 1 {
		t.Fatalf("writes %v, result %+v", api.writes, res)
	}
}

func TestOnboardRequiresAVirtualNumberOnlyWhenALineIsMissing(t *testing.T) {
	api := newFakeDataAPI()
	in := newOperatorInput()
	in.VirtualNumber = ""
	if _, err := runOnboard(in, api.call, nil, fixedPassword); err == nil || !strings.Contains(err.Error(), "--virtual-number") {
		t.Fatalf("err = %v", err)
	}
}

func TestGeneratedOperatorPasswordsMixClasses(t *testing.T) {
	for i := 0; i < 50; i++ {
		p, err := generateOperatorPassword()
		if err != nil || len(p) != 12 || !strings.ContainsAny(p, "abcdefghijkmnpqrstuvwxyz") || !strings.ContainsAny(p, "ABCDEFGHJKLMNPQRSTUVWXYZ") || !strings.ContainsAny(p, "23456789") {
			t.Fatalf("password %q err %v", p, err)
		}
	}
}
