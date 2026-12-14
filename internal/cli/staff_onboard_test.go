package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"uis-cli/internal/portal"
)

// fakeDataAPI keeps employees and SIP lines in memory and records every write.
// Like the production account (no «Консультант» component) it refuses any
// `operator` block, and create.employees makes no login.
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
	if _, ok := p["operator"]; ok {
		return nil, exitf(6, "parameter_component_disabled: operator")
	}
	switch method {
	case "get.employees":
		filter := p["filter"].(map[string]interface{})
		rows := []interface{}{}
		for _, e := range f.employees {
			field := filter["field"].(string)
			if (field == "id" && e["id"] == filter["value"]) || (field != "id" && e[field] != "" && e[field] == filter["value"]) {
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
		e := map[string]interface{}{"id": id, "login": "", "full_name": p["last_name"], "phone_numbers": []interface{}{}}
		f.apply(e, p)
		f.employees[id] = e
		return json.Marshal(map[string]interface{}{"data": map[string]interface{}{"id": id}})
	case "update.employees":
		f.apply(f.employees[p["id"].(int64)], p)
		return json.RawMessage(`{}`), nil
	case "create.sip_lines":
		f.addLine(p["employee_id"].(int64), p["virtual_phone_number"].(string))
		return json.RawMessage(`{"data":{"id":7000}}`), nil
	}
	return nil, errors.New("unexpected method " + method)
}

func (f *fakeDataAPI) addLine(id int64, virtual string) {
	f.lines = append(f.lines, map[string]interface{}{"id": int64(7000), "employee_id": id, "phone_number": "067000", "virtual_phone_number": virtual, "status": "active", "type": "in_out", "physical_state": "Не зарегистрирован"})
	e := f.employees[id]
	e["phone_numbers"] = append(e["phone_numbers"].([]interface{}), map[string]interface{}{"phone_number": "067000", "channels_count": 1, "dial_time": 60, "status": "active"})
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
		default:
			e[k] = v
		}
	}
}

// fakeCabinet models the cabinet card, licences and seats of the employees in
// api. Credentials mirror the login into the Data API; telephony needs `va`;
// giving `va` can make UIS create a SIP line (lineOnVA).
type fakeCabinet struct {
	api      *fakeDataAPI
	cards    map[int64]*portal.EmployeeCard
	licences map[int64]map[string]bool
	seats    map[string]*portal.LicenceSeat
	lineOnVA bool
	err      error
	writes   []string
	password string
}

func newFakeCabinet(api *fakeDataAPI) *fakeCabinet {
	return &fakeCabinet{api: api, cards: map[int64]*portal.EmployeeCard{}, licences: map[int64]map[string]bool{},
		seats: map[string]*portal.LicenceSeat{"va": {Total: 20, Used: 19}, "call_center_employee": {Total: 15, Used: 14}}}
}

func (c *fakeCabinet) card(id int64) *portal.EmployeeCard {
	if c.cards[id] == nil {
		c.cards[id] = &portal.EmployeeCard{}
	}
	return c.cards[id]
}

func (c *fakeCabinet) lic(id int64) map[string]bool {
	if c.licences[id] == nil {
		c.licences[id] = map[string]bool{"va": false, "call_center_employee": false}
	}
	return c.licences[id]
}

func (c *fakeCabinet) Card(id int64) (portal.EmployeeCard, error) {
	if c.err != nil {
		return portal.EmployeeCard{}, c.err
	}
	return *c.card(id), nil
}

func (c *fakeCabinet) SetCredentials(id int64, login, password string) error {
	c.writes = append(c.writes, "credentials")
	card := c.card(id)
	card.Login, card.HasUser, c.password = login, true, password
	if card.AppRoleID == "" {
		card.AppRoleID = "230008"
	}
	c.api.employees[id]["login"] = login
	return nil
}

func (c *fakeCabinet) Licences(id int64) (map[string]bool, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.lic(id), nil
}

func (c *fakeCabinet) Seats() (map[string]*portal.LicenceSeat, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.seats, nil
}

func (c *fakeCabinet) SetLicences(id int64, patch map[string]bool) error {
	c.writes = append(c.writes, "licences")
	for k, v := range patch {
		if v && !c.seats[k].Free() {
			return exitf(7, "no seat")
		}
	}
	for k, v := range patch {
		if v {
			c.seats[k].Used++
		}
		c.lic(id)[k] = v
		if k == "va" && v && c.lineOnVA {
			c.api.addLine(id, "79900178013")
		}
	}
	return nil
}

func (c *fakeCabinet) ActivateTelephony(id int64) error {
	c.writes = append(c.writes, "telephony")
	if !c.lic(id)["va"] {
		return exitf(6, "telephony inactive")
	}
	c.card(id).Active = true
	return nil
}

func (c *fakeCabinet) EnableClickToCall(id int64) error {
	c.writes = append(c.writes, "click_to_call")
	if !c.card(id).Active {
		return exitf(2, "softphone inactive")
	}
	c.card(id).ClickToCallAutoAnswer = true
	return nil
}

func fixedPassword() (string, error) { return "Pass1234word", nil }

func newOperatorInput() onboardInput {
	return onboardInput{LastName: "Иванова", FirstName: "Мария", Email: "op@example.test", DisplayName: "Иванова Мария", GroupIDs: []int64{632134}, VirtualNumber: "79680635104"}
}

func TestOnboardCreatesAFullSoftphoneOperator(t *testing.T) {
	api := newFakeDataAPI()
	cab := newFakeCabinet(api)
	res, err := runOnboard(newOperatorInput(), api.call, cab, fixedPassword)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"create_employee", "set_operator_credentials", "assign_licences", "activate_telephony", "create_sip_line", "set_phone_params", "enable_click_to_call_auto_answer"}
	if strings.Join(res.Actions, ",") != strings.Join(want, ",") {
		t.Fatalf("actions = %v", res.Actions)
	}
	if !res.Ready || !res.PasswordSet || res.SoftphonePassword != "Pass1234word" || res.SoftphoneLogin != "op@example.test" || res.SIPLogin != "067000" {
		t.Fatalf("result = %+v", res)
	}
	e := api.employees[900]
	if e["call_recording"] != "all" || e["calls_available"] != true || e["login"] != "op@example.test" {
		t.Fatalf("employee = %v", e)
	}
	phones, _ := json.Marshal(e["phone_numbers"])
	if string(phones) != `[{"channels_count":2,"dial_time":30,"phone_number":"067000","status":"active"}]` {
		t.Fatalf("phones = %s", phones)
	}
	if lic := cab.licences[900]; !lic["va"] || lic["call_center_employee"] {
		t.Fatalf("licences = %v (call-centre only on request)", lic)
	}
}

func TestOnboardRefusesWithoutAFreeTelephonySeatBeforeAnyWrite(t *testing.T) {
	api := newFakeDataAPI()
	cab := newFakeCabinet(api)
	cab.seats["va"] = &portal.LicenceSeat{Total: 20, Used: 20}
	_, err := runOnboard(newOperatorInput(), api.call, cab, fixedPassword)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 7 || !strings.Contains(exit.Msg, "20 of 20 used") || strings.Contains(exit.Msg, "--reset-password") {
		t.Fatalf("err = %v", err)
	}
	if len(api.writes) != 0 || len(cab.writes) != 0 {
		t.Fatalf("wrote %v %v", api.writes, cab.writes)
	}
}

func TestOnboardWritesNeedThePrivateSession(t *testing.T) {
	api := newFakeDataAPI()
	_, err := runOnboard(newOperatorInput(), api.call, nil, fixedPassword)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 3 || exit.Details["recovery"] != privateAuthRecovery || len(api.writes) != 0 {
		t.Fatalf("err = %v, writes %v", err, api.writes)
	}
}

func TestOnboardCallCentreLicenceOnlyFromAFreeSeat(t *testing.T) {
	in := newOperatorInput()
	in.CallCenterLicence = true

	api := newFakeDataAPI()
	cab := newFakeCabinet(api)
	res, err := runOnboard(in, api.call, cab, fixedPassword)
	if err != nil || !cab.licences[900]["call_center_employee"] || len(res.Warnings) != 0 {
		t.Fatalf("free seat: err=%v licences=%v warnings=%v", err, cab.licences[900], res.Warnings)
	}

	api = newFakeDataAPI()
	cab = newFakeCabinet(api)
	cab.seats["call_center_employee"] = &portal.LicenceSeat{Total: 15, Used: 15}
	res, err = runOnboard(in, api.call, cab, fixedPassword)
	if err != nil || cab.licences[900]["call_center_employee"] || !res.Ready || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "15 of 15") {
		t.Fatalf("full pool: err=%v licences=%v result=%+v", err, cab.licences[900], res)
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
	_, err := runOnboard(newOperatorInput(), failing, newFakeCabinet(api), fixedPassword)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 9 || !strings.Contains(exit.Msg, "--reset-password") {
		t.Fatalf("err = %v", err)
	}

	// A known password (--password-file) needs no recovery hint.
	fresh := newFakeDataAPI()
	failingFresh := func(method string, p map[string]interface{}) (json.RawMessage, error) {
		if method == "create.sip_lines" {
			return nil, exitf(9, "UIS rejected the SIP line")
		}
		return fresh.call(method, p)
	}
	in := newOperatorInput()
	in.Password = "Known1234pass"
	_, err = runOnboard(in, failingFresh, newFakeCabinet(fresh), func() (string, error) { return in.Password, nil })
	if err == nil || strings.Contains(err.Error(), "--reset-password") {
		t.Fatalf("known password err = %v", err)
	}

	// Without an issued password the original error stays as is.
	_, err = runOnboard(onboardInput{EmployeeID: 12345}, api.call, newFakeCabinet(api), fixedPassword)
	if err == nil || strings.Contains(err.Error(), "--reset-password") {
		t.Fatalf("err = %v", err)
	}
}

func TestOnboardResumeFindsTheEmployeeAndIssuesNoPassword(t *testing.T) {
	// A first run stopped right after create: no login yet, found again by email.
	api2 := newFakeDataAPI()
	cab2 := newFakeCabinet(api2)
	stopAfterCreate := func(method string, p map[string]interface{}) (json.RawMessage, error) {
		raw, err := api2.call(method, p)
		if method == "create.employees" {
			cab2.err = errors.New("cabinet down after create")
		}
		return raw, err
	}
	if _, err := runOnboard(newOperatorInput(), stopAfterCreate, cab2, fixedPassword); err == nil {
		t.Fatal("expected the interrupted run to fail")
	}
	cab2.err = nil
	if _, err := runOnboard(newOperatorInput(), api2.call, cab2, fixedPassword); err != nil {
		t.Fatal(err)
	}
	if len(api2.employees) != 1 {
		t.Fatalf("resume created a duplicate: %d employees", len(api2.employees))
	}

	api2.writes, cab2.writes = nil, nil
	res, err := runOnboard(newOperatorInput(), api2.call, cab2, fixedPassword)
	if err != nil {
		t.Fatal(err)
	}
	if len(api2.writes) != 0 || len(cab2.writes) != 0 || len(res.Actions) != 0 || res.SoftphonePassword != "" || !res.Ready {
		t.Fatalf("rerun wrote %v %v, result %+v", api2.writes, cab2.writes, res)
	}
}

func TestOnboardCompletesLegacyEmployeeKeepingGroupsAndPhones(t *testing.T) {
	api := newFakeDataAPI()
	api.employees[42] = map[string]interface{}{
		"id": int64(42), "login": "legacy@example.test", "full_name": "Петров Пётр",
		"groups":        []interface{}{map[string]interface{}{"group_id": 768814}},
		"phone_numbers": []interface{}{map[string]interface{}{"phone_number": "0596220", "channels_count": 1, "dial_time": 60, "status": "active"}, map[string]interface{}{"phone_number": "79001234567", "channels_count": 1, "dial_time": 20, "status": "inactive"}},
	}
	api.lines = []map[string]interface{}{{"id": int64(5419977), "employee_id": int64(42), "phone_number": "0596220", "virtual_phone_number": "79615146236", "status": "active", "type": "in_out"}}
	cab := newFakeCabinet(api)
	// Legacy card: role kept, login on the card but no cabinet user behind it.
	cab.cards[42] = &portal.EmployeeCard{Login: "legacy@example.test", AppRoleID: "51"}
	res, err := runOnboard(onboardInput{EmployeeID: 42, GroupIDs: []int64{632134}}, api.call, cab, fixedPassword)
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
	if res.SoftphoneLogin != "legacy@example.test" || res.SoftphonePassword == "" || !res.Ready || cab.cards[42].AppRoleID != "51" {
		t.Fatalf("result = %+v card = %+v", res, cab.cards[42])
	}
}

func TestOnboardUsesTheSIPLineUISCreatesWithTheLicence(t *testing.T) {
	api := newFakeDataAPI()
	cab := newFakeCabinet(api)
	cab.lineOnVA = true
	in := newOperatorInput()
	in.VirtualNumber = ""
	res, err := runOnboard(in, api.call, cab, fixedPassword)
	if err != nil {
		t.Fatal(err)
	}
	if len(api.lines) != 1 || strings.Contains(strings.Join(res.Actions, ","), "create_sip_line") || res.VirtualNumber != "79900178013" || !res.Ready {
		t.Fatalf("lines %d, result %+v", len(api.lines), res)
	}
}

func TestOnboardKnownPasswordIsSetButNeverPrinted(t *testing.T) {
	api := newFakeDataAPI()
	cab := newFakeCabinet(api)
	in := newOperatorInput()
	in.Password = "Known1234pass"
	res, err := runOnboard(in, api.call, cab, func() (string, error) { return in.Password, nil })
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(res)
	if cab.password != "Known1234pass" || !res.PasswordSet || strings.Contains(string(out), "Known1234pass") {
		t.Fatalf("password %q, result %s", cab.password, out)
	}

	// An existing login keeps its password unless --reset-password.
	cab.writes = nil
	res, err = runOnboard(in, api.call, cab, func() (string, error) { return "Other1234pass", nil })
	if err != nil || len(cab.writes) != 0 || res.PasswordSet || len(res.Warnings) != 1 {
		t.Fatalf("err %v writes %v result %+v", err, cab.writes, res)
	}
	in.ResetPassword = true
	if _, err := runOnboard(in, api.call, cab, func() (string, error) { return "Other1234pass", nil }); err != nil || cab.password != "Other1234pass" {
		t.Fatalf("reset err %v password %q", err, cab.password)
	}
}

func TestOnboardCheckNeverWritesAndCabinetFailureIsAWarning(t *testing.T) {
	api := newFakeDataAPI()
	api.employees[42] = map[string]interface{}{"id": int64(42), "login": "x@example.test"}
	cab := newFakeCabinet(api)
	cab.err = errors.New("down")
	res, err := runOnboard(onboardInput{EmployeeID: 42, Check: true}, api.call, cab, fixedPassword)
	if err != nil {
		t.Fatal(err)
	}
	if len(api.writes) != 0 || len(cab.writes) != 0 || res.Ready || len(res.Warnings) != 1 {
		t.Fatalf("writes %v %v, result %+v", api.writes, cab.writes, res)
	}
	if res, err = runOnboard(onboardInput{EmployeeID: 42, Check: true}, api.call, nil, fixedPassword); err != nil || res.Ready || len(res.Warnings) != 1 {
		t.Fatalf("no session: err %v result %+v", err, res)
	}
}

func TestOnboardRequiresAVirtualNumberOnlyWhenALineIsMissing(t *testing.T) {
	api := newFakeDataAPI()
	in := newOperatorInput()
	in.VirtualNumber = ""
	if _, err := runOnboard(in, api.call, newFakeCabinet(api), fixedPassword); err == nil || !strings.Contains(err.Error(), "--virtual-number") {
		t.Fatalf("err = %v", err)
	}
}

func TestOnboardPasswordFileTakesTheFirstLine(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		body, want string
		ok         bool
	}{
		{"Known1234pass\nignored\n", "Known1234pass", true},
		{"Known1234pass\r\n", "Known1234pass", true},
		{"short\n", "", false},
		{" spaced1234 \n", "", false},
		{strings.Repeat("a", 65), "", false},
	} {
		path := filepath.Join(dir, "pw")
		if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readPasswordFile(path)
		if (err == nil) != tc.ok || got != tc.want {
			t.Fatalf("%q: got %q err %v", tc.body, got, err)
		}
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
