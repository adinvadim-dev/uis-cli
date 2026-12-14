package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"uis-cli/internal/portal"
)

// Softphone onboarding standard, reverse-engineered on 2026-12-14 from the
// operators already working in the UIS Softphone (Data API employees/SIP lines
// and cabinet softphone cards). The Softphone, web RMO and UIS Mobile sign in
// with the workplace login/password of the cabinet card; the first SIP line of
// the employee registers after sign-in. Telephony needs the `va` licence.
// Click-to-call auto-answer was on for 16 of 17 operators; hiding numbers,
// outgoing auto-answer and multiterminal vary per operator and are never
// touched here. The account has no «Консультант» component, so the Data API
// `operator` block is refused (parameter_component_disabled) and never sent.
const (
	onboardChannels = 2
	onboardDialTime = 30
)

var onboardCallTypes = []string{"external", "internal"}
var onboardDirections = []string{"in", "out"}
var virtualNumberPattern = regexp.MustCompile(`^7\d{10}$`)

type onboardInput struct {
	EmployeeID    int64
	LastName      string
	FirstName     string
	Email         string
	DisplayName   string
	GroupIDs      []int64
	VirtualNumber string
	ResetPassword bool
	Check         bool
	// CallCenterLicence also gives «Сотрудник КЦ» (autodial) when a seat is free.
	CallCenterLicence bool
	// Password comes from --password-file (same as elsewhere); empty generates one.
	Password string
}

type onboardPhone struct {
	PhoneNumber   string `json:"phone_number"`
	ChannelsCount int    `json:"channels_count"`
	DialTime      int    `json:"dial_time"`
	Status        string `json:"status"`
}

type onboardEmployee struct {
	ID       int64  `json:"id"`
	Login    string `json:"login"`
	Email    string `json:"email"`
	FullName string `json:"full_name"`
	Groups   []struct {
		GroupID int64 `json:"group_id"`
	} `json:"groups"`
	PhoneNumbers   []onboardPhone `json:"phone_numbers"`
	CallsAvailable bool           `json:"calls_available"`
	CallRecording  string         `json:"call_recording"`
	InTypes        []string       `json:"allowed_in_call_types"`
	OutTypes       []string       `json:"allowed_out_call_types"`
	InExtDirs      []string       `json:"in_external_allowed_call_directions"`
	InIntDirs      []string       `json:"in_internal_allowed_call_directions"`
	OutExtDirs     []string       `json:"out_external_allowed_call_directions"`
	OutIntDirs     []string       `json:"out_internal_allowed_call_directions"`
}

type onboardSIPLine struct {
	ID            int64  `json:"id"`
	PhoneNumber   string `json:"phone_number"`
	VirtualNumber string `json:"virtual_phone_number"`
	Status        string `json:"status"`
	Type          string `json:"type"`
	PhysicalState string `json:"physical_state"`
}

type onboardCheck struct {
	Key    string `json:"key"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type onboardResult struct {
	EmployeeID        int64          `json:"employee_id,omitempty"`
	SIPLineID         int64          `json:"sip_line_id,omitempty"`
	SIPLogin          string         `json:"sip_login,omitempty"`
	VirtualNumber     string         `json:"virtual_phone_number,omitempty"`
	SoftphoneLogin    string         `json:"softphone_login,omitempty"`
	SoftphonePassword string         `json:"softphone_password,omitempty"`
	PasswordSet       bool           `json:"password_set"`
	Ready             bool           `json:"ready"`
	Actions           []string       `json:"actions"`
	Checks            []onboardCheck `json:"checks"`
	Warnings          []string       `json:"warnings"`
}

// onboardRPC calls one Data API method; writes are dispatched once.
type onboardRPC func(method string, params map[string]interface{}) (json.RawMessage, error)

// onboardCabinet is the cabinet side: card login/role/telephony, licences and
// seats. Writes are sent once and verified by read-back in the portal adapter.
type onboardCabinet interface {
	Card(employeeID int64) (portal.EmployeeCard, error)
	SetCredentials(employeeID int64, login, password string) error
	Licences(employeeID int64) (map[string]bool, error)
	Seats() (map[string]*portal.LicenceSeat, error)
	SetLicences(employeeID int64, patch map[string]bool) error
	ActivateTelephony(employeeID int64) error
	EnableClickToCall(employeeID int64) error
}

// operatorLogin is the softphone login as the Data API mirrors it from the
// cabinet user; empty until the card credentials are set.
func operatorLogin(e *onboardEmployee) string {
	if e == nil {
		return ""
	}
	return e.Login
}

func describeSeat(s *portal.LicenceSeat) string {
	if s == nil {
		return "no purchased seats"
	}
	return fmt.Sprintf("%d of %d used", s.Used, s.Total)
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range b {
		found := false
		for _, y := range a {
			if x == y {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func callProfile() map[string]interface{} {
	return map[string]interface{}{
		"calls_available":                      true,
		"allowed_in_call_types":                onboardCallTypes,
		"allowed_out_call_types":               onboardCallTypes,
		"in_external_allowed_call_directions":  onboardDirections,
		"in_internal_allowed_call_directions":  onboardDirections,
		"out_external_allowed_call_directions": onboardDirections,
		"out_internal_allowed_call_directions": onboardDirections,
		"call_recording":                       "all",
	}
}

func callProfileOK(e *onboardEmployee) bool {
	return e.CallsAvailable && e.CallRecording == "all" &&
		sameSet(e.InTypes, onboardCallTypes) && sameSet(e.OutTypes, onboardCallTypes) &&
		sameSet(e.InExtDirs, onboardDirections) && sameSet(e.InIntDirs, onboardDirections) &&
		sameSet(e.OutExtDirs, onboardDirections) && sameSet(e.OutIntDirs, onboardDirections)
}

func missingGroups(e *onboardEmployee, want []int64) []int64 {
	var missing []int64
	for _, id := range want {
		found := false
		for _, g := range e.Groups {
			if g.GroupID == id {
				found = true
			}
		}
		if !found {
			missing = append(missing, id)
		}
	}
	return missing
}

func linePhone(e *onboardEmployee, line *onboardSIPLine) *onboardPhone {
	if e == nil || line == nil {
		return nil
	}
	for i := range e.PhoneNumbers {
		if e.PhoneNumbers[i].PhoneNumber == line.PhoneNumber {
			return &e.PhoneNumbers[i]
		}
	}
	return nil
}

func phoneOK(e *onboardEmployee, line *onboardSIPLine) bool {
	p := linePhone(e, line)
	return p != nil && p.ChannelsCount == onboardChannels && p.DialTime == onboardDialTime && (p.Status == "" || p.Status == "active")
}

func generateOperatorPassword() (string, error) {
	sets := []string{"abcdefghijkmnpqrstuvwxyz", "ABCDEFGHJKLMNPQRSTUVWXYZ", "23456789"}
	all := strings.Join(sets, "")
	pick := func(s string) (byte, error) {
		n, e := rand.Int(rand.Reader, big.NewInt(int64(len(s))))
		if e != nil {
			return 0, e
		}
		return s[n.Int64()], nil
	}
	out := make([]byte, 0, 12)
	for _, s := range sets {
		c, e := pick(s)
		if e != nil {
			return "", e
		}
		out = append(out, c)
	}
	for len(out) < 12 {
		c, e := pick(all)
		if e != nil {
			return "", e
		}
		out = append(out, c)
	}
	for i := len(out) - 1; i > 0; i-- {
		n, e := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if e != nil {
			return "", e
		}
		j := n.Int64()
		out[i], out[j] = out[j], out[i]
	}
	return string(out), nil
}

func decodeRows[T any](raw json.RawMessage) ([]T, error) {
	var page struct {
		Data []T `json:"data"`
	}
	if e := json.Unmarshal(raw, &page); e != nil {
		return nil, exitf(7, "Unexpected Data API response shape")
	}
	return page.Data, nil
}

func onboardReadEmployee(call onboardRPC, field string, value interface{}) ([]onboardEmployee, error) {
	raw, e := call("get.employees", map[string]interface{}{"filter": map[string]interface{}{"field": field, "operator": "=", "value": value}})
	if e != nil {
		return nil, e
	}
	return decodeRows[onboardEmployee](raw)
}

func onboardReadLine(call onboardRPC, employeeID int64) (*onboardSIPLine, error) {
	raw, e := call("get.sip_lines", map[string]interface{}{"filter": map[string]interface{}{"field": "employee_id", "operator": "=", "value": employeeID}})
	if e != nil {
		return nil, e
	}
	lines, e := decodeRows[onboardSIPLine](raw)
	if e != nil || len(lines) == 0 {
		return nil, e
	}
	// UIS registers only the first line of an employee in the softphone.
	return &lines[0], nil
}

// runOnboard creates or completes one employee. Every step derives from a fresh
// read, so a rerun continues from the first missing step; nothing is deleted.
// An employee created by an earlier run is found again by its email.
func runOnboard(in onboardInput, call onboardRPC, cabinet onboardCabinet, password func() (string, error)) (onboardResult, error) {
	res, e := runOnboardSteps(in, call, cabinet, password)
	if e != nil && res.SoftphonePassword != "" {
		// The issued password is never printed on failure, so a plain rerun
		// would leave nobody knowing it: point to the recovery path instead.
		hint := "; the softphone password issued in this run is not shown: rerun with --reset-password"
		var exit *ExitError
		if errors.As(e, &exit) {
			return res, &ExitError{Code: exit.Code, Msg: exit.Msg + hint, Details: exit.Details}
		}
		return res, fmt.Errorf("%w%s", e, hint)
	}
	return res, e
}

// onboardFind resolves the employee: by ID, by login (= email once credentials
// are set), else by email among employees still without a login.
func onboardFind(call onboardRPC, in onboardInput) (*onboardEmployee, error) {
	if in.EmployeeID > 0 {
		rows, e := onboardReadEmployee(call, "id", in.EmployeeID)
		if e != nil {
			return nil, e
		}
		if len(rows) != 1 {
			return nil, exitf(5, "Employee %d not found", in.EmployeeID)
		}
		return &rows[0], nil
	}
	rows, e := onboardReadEmployee(call, "login", in.Email)
	if e != nil {
		return nil, e
	}
	if len(rows) > 1 {
		return nil, exitf(2, "Several employees have this login; pass --employee-id")
	}
	if len(rows) == 1 {
		return &rows[0], nil
	}
	rows, e = onboardReadEmployee(call, "email", in.Email)
	if e != nil {
		return nil, e
	}
	var fresh []onboardEmployee
	for _, r := range rows {
		if r.Login == "" {
			fresh = append(fresh, r)
		}
	}
	if len(fresh) > 1 {
		return nil, exitf(2, "Several employees without a login have this email; pass --employee-id")
	}
	if len(fresh) == 1 {
		return &fresh[0], nil
	}
	return nil, nil
}

func onboardReread(call onboardRPC, emp *onboardEmployee) *onboardEmployee {
	if rows, e := onboardReadEmployee(call, "id", emp.ID); e == nil && len(rows) == 1 {
		return &rows[0]
	}
	return emp
}

func runOnboardSteps(in onboardInput, call onboardRPC, cabinet onboardCabinet, password func() (string, error)) (onboardResult, error) {
	res := onboardResult{Actions: []string{}, Warnings: []string{}}
	emp, e := onboardFind(call, in)
	if e != nil {
		return res, e
	}

	var line *onboardSIPLine
	if emp != nil {
		if line, e = onboardReadLine(call, emp.ID); e != nil {
			return res, e
		}
	}

	if !in.Check {
		if cabinet == nil {
			return res, &ExitError{Code: 3, Msg: "Private session unavailable: the softphone login, licences and telephony are set only in the UIS cabinet; run " + privateAuthRecovery, Details: map[string]interface{}{"recovery": privateAuthRecovery}}
		}
		// Before any write: without a telephony seat the operator cannot work at all.
		seats, e := cabinet.Seats()
		if e != nil {
			return res, e
		}
		var licences map[string]bool
		if emp != nil {
			if licences, e = cabinet.Licences(emp.ID); e != nil {
				return res, e
			}
		}
		if !licences["va"] && !seats["va"].Free() {
			return res, exitf(7, "No free «Сотрудник ВАТС» (va) seat in UIS (%s): free one from an inactive employee or buy more; nothing was changed", describeSeat(seats["va"]))
		}

		if emp == nil {
			if in.LastName == "" || in.Email == "" || len(in.GroupIDs) == 0 {
				return res, exitf(2, "--last-name, --email and --group-id are required to create an employee")
			}
			p := callProfile()
			p["last_name"] = in.LastName
			if in.FirstName != "" {
				p["first_name"] = in.FirstName
			}
			p["email"] = in.Email
			p["status"] = "available"
			p["groups"] = in.GroupIDs
			raw, e := call("create.employees", p)
			if e != nil {
				return res, e
			}
			var created struct {
				Data struct {
					ID int64 `json:"id"`
				} `json:"data"`
			}
			if json.Unmarshal(raw, &created) != nil || created.Data.ID <= 0 {
				return res, exitf(9, "create.employees returned no id; rerun with the same --email to resume")
			}
			res.Actions = append(res.Actions, "create_employee")
			rows, e := onboardReadEmployee(call, "id", created.Data.ID)
			if e != nil || len(rows) != 1 {
				return res, exitf(9, "Created employee %d is not readable yet; rerun to continue", created.Data.ID)
			}
			emp = &rows[0]
		} else {
			patch := map[string]interface{}{}
			if !callProfileOK(emp) {
				patch = callProfile()
			}
			if missing := missingGroups(emp, in.GroupIDs); len(missing) > 0 {
				ids := []int64{}
				for _, g := range emp.Groups {
					ids = append(ids, g.GroupID)
				}
				// groups replaces the membership: keep current groups.
				patch["groups"] = append(ids, missing...)
			}
			if len(patch) > 0 {
				patch["id"] = emp.ID
				if _, e := call("update.employees", patch); e != nil {
					return res, e
				}
				res.Actions = append(res.Actions, "update_profile")
			}
		}

		card, e := cabinet.Card(emp.ID)
		if e != nil {
			return res, e
		}
		if card.Login == "" || !card.HasUser || in.ResetPassword {
			login := card.Login
			if login == "" {
				login = emp.Login
			}
			if login == "" {
				login = in.Email
			}
			if login == "" {
				return res, exitf(2, "Employee has no login; pass --email")
			}
			pw, e := password()
			if e != nil {
				return res, exitf(1, "Cannot generate a password")
			}
			if in.Password == "" {
				// Recorded before the write: an ambiguous save still points to --reset-password.
				res.SoftphonePassword = pw
			}
			if e := cabinet.SetCredentials(emp.ID, login, pw); e != nil {
				return res, e
			}
			res.PasswordSet = true
			res.Actions = append(res.Actions, "set_operator_credentials")
		} else if in.Password != "" {
			res.Warnings = append(res.Warnings, "password not applied: the softphone login is already set; add --reset-password to change it")
		}

		if licences == nil {
			if licences, e = cabinet.Licences(emp.ID); e != nil {
				return res, e
			}
		}
		give := map[string]bool{}
		if !licences["va"] {
			give["va"] = true
		}
		if in.CallCenterLicence && !licences["call_center_employee"] {
			if seats["call_center_employee"].Free() {
				give["call_center_employee"] = true
			} else {
				res.Warnings = append(res.Warnings, "call-centre licence not given: no free «Сотрудник КЦ» seat ("+describeSeat(seats["call_center_employee"])+")")
			}
		}
		if len(give) > 0 {
			if e := cabinet.SetLicences(emp.ID, give); e != nil {
				return res, e
			}
			res.Actions = append(res.Actions, "assign_licences")
		}

		if card, e = cabinet.Card(emp.ID); e != nil {
			return res, e
		}
		if !card.Active {
			if e := cabinet.ActivateTelephony(emp.ID); e != nil {
				return res, e
			}
			res.Actions = append(res.Actions, "activate_telephony")
		}

		// Giving `va` can make UIS create a SIP line itself: read before creating.
		if line, e = onboardReadLine(call, emp.ID); e != nil {
			return res, e
		}
		if line == nil {
			if !virtualNumberPattern.MatchString(in.VirtualNumber) {
				return res, exitf(2, "--virtual-number 7XXXXXXXXXX is required: the employee has no SIP line")
			}
			if _, e := call("create.sip_lines", map[string]interface{}{"employee_id": emp.ID, "virtual_phone_number": in.VirtualNumber}); e != nil {
				return res, e
			}
			res.Actions = append(res.Actions, "create_sip_line")
			if line, e = onboardReadLine(call, emp.ID); e != nil || line == nil {
				return res, exitf(9, "Created SIP line is not listed yet; rerun to continue")
			}
		}
		emp = onboardReread(call, emp)

		if !phoneOK(emp, line) && line.PhoneNumber != "" {
			// update.employees replaces the whole list: line first, others kept.
			phones := []interface{}{map[string]interface{}{"phone_number": line.PhoneNumber, "channels_count": onboardChannels, "dial_time": onboardDialTime, "status": "active"}}
			for _, p := range emp.PhoneNumbers {
				if p.PhoneNumber == line.PhoneNumber {
					continue
				}
				status := p.Status
				if status != "inactive" {
					status = "active"
				}
				phones = append(phones, map[string]interface{}{"phone_number": p.PhoneNumber, "channels_count": p.ChannelsCount, "dial_time": p.DialTime, "status": status})
			}
			if _, e := call("update.employees", map[string]interface{}{"id": emp.ID, "phone_numbers": phones}); e != nil {
				return res, e
			}
			res.Actions = append(res.Actions, "set_phone_params")
		}

		if !card.ClickToCallAutoAnswer {
			if e := cabinet.EnableClickToCall(emp.ID); e != nil {
				return res, e
			}
			res.Actions = append(res.Actions, "enable_click_to_call_auto_answer")
		}
	}

	if emp != nil && len(res.Actions) > 0 {
		emp = onboardReread(call, emp)
	}

	// Checks reflect the final state from fresh reads.
	push := func(key string, ok bool, detail string) {
		res.Checks = append(res.Checks, onboardCheck{Key: key, OK: ok, Detail: detail})
	}
	push("employee", emp != nil, "")
	var card *portal.EmployeeCard
	var licences map[string]bool
	if emp != nil {
		res.EmployeeID = emp.ID
		res.SoftphoneLogin = operatorLogin(emp)
		push("groups", len(missingGroups(emp, in.GroupIDs)) == 0, "")
		push("calls", callProfileOK(emp), "")
		if cabinet != nil {
			if c, e := cabinet.Card(emp.ID); e == nil {
				card = &c
				if c.Login != "" {
					res.SoftphoneLogin = c.Login
				}
			}
			if l, e := cabinet.Licences(emp.ID); e == nil {
				licences = l
			}
			if card == nil || licences == nil {
				res.Warnings = append(res.Warnings, "cabinet unavailable: login, licences and telephony not checked")
			}
		} else {
			res.Warnings = append(res.Warnings, "private session unavailable: login, licences and telephony not checked; run "+privateAuthRecovery)
		}
		push("operator_login", card != nil && card.Login != "" && card.HasUser, "")
		push("va_licence", licences["va"], "")
		push("telephony", card != nil && card.Active, "")
	}
	push("sip_line", line != nil && line.Status == "active" && (line.Type == "" || line.Type == "in_out"), "")
	push("phone_params", emp != nil && line != nil && phoneOK(emp, line), "")
	if line != nil {
		res.SIPLineID, res.SIPLogin, res.VirtualNumber = line.ID, line.PhoneNumber, line.VirtualNumber
	}
	if emp != nil {
		push("click_to_call", card != nil && card.ClickToCallAutoAnswer, "")
		push("call_center_licence", licences["call_center_employee"], "autodial")
	}
	if line != nil {
		push("registration", strings.EqualFold(line.PhysicalState, "Зарегистрирован") || strings.EqualFold(line.PhysicalState, "registered"), line.PhysicalState)
	}
	res.Ready = true
	for _, c := range res.Checks {
		// Registration happens on sign-in; the call-centre seat is optional.
		if c.Key != "registration" && c.Key != "call_center_licence" && !c.OK {
			res.Ready = false
		}
	}
	return res, nil
}

type portalCabinet struct {
	ctx    context.Context
	client *portal.Client
}

func cabinetID(id int64) string { return strconv.FormatInt(id, 10) }

func (p portalCabinet) Card(id int64) (portal.EmployeeCard, error) {
	c, e := p.client.StaffCard(p.ctx, cabinetID(id))
	return c, operationError(e)
}

func (p portalCabinet) SetCredentials(id int64, login, password string) error {
	return operationError(p.client.StaffSetCredentials(p.ctx, cabinetID(id), login, password))
}

func (p portalCabinet) Licences(id int64) (map[string]bool, error) {
	row, e := p.client.StaffLicences(p.ctx, cabinetID(id))
	return row.Licences, operationError(e)
}

func (p portalCabinet) Seats() (map[string]*portal.LicenceSeat, error) {
	s, e := p.client.StaffLicenceSeats(p.ctx)
	return s, operationError(e)
}

func (p portalCabinet) SetLicences(id int64, patch map[string]bool) error {
	_, _, e := p.client.StaffSetLicences(p.ctx, cabinetID(id), patch)
	return operationError(e)
}

func (p portalCabinet) ActivateTelephony(id int64) error {
	_, e := p.client.StaffActivateTelephony(p.ctx, cabinetID(id))
	return operationError(e)
}

func (p portalCabinet) EnableClickToCall(id int64) error {
	_, e := p.client.StaffUpdate(p.ctx, "softphone", cabinetID(id), portal.Object{"is_click_to_call_auto_answer_enabled": true})
	return operationError(e)
}

// readPasswordFile takes the first line of a private file, so the softphone
// password can equal the one set elsewhere (Medivey) without a shell argument.
func readPasswordFile(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", exitf(2, "Cannot read password file")
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, 4096))
	if e != nil {
		return "", exitf(2, "Cannot read password file")
	}
	pw := strings.TrimRight(strings.SplitN(string(b), "\n", 2)[0], "\r")
	if n := len([]rune(pw)); n < 8 || n > 64 || strings.TrimSpace(pw) != pw {
		return "", exitf(2, "Password file: the first line must be 8–64 characters without surrounding spaces")
	}
	return pw, nil
}

func newStaffOnboard(g *globalFlags) *cobra.Command {
	var in onboardInput
	var groups []string
	var passwordFile string
	cmd := &cobra.Command{
		Use:   "onboard",
		Short: "Create or complete an employee for the UIS Softphone (Data API + cabinet card, licences)",
		Long: "Creates the employee with every call type and full recording; sets the softphone login (= email) and password, keeping\n" +
			"the cabinet role or giving «Оператор»; gives the «Сотрудник ВАТС» licence (only from a free seat) and turns telephony on;\n" +
			"an in_out SIP line on --virtual-number with 2 channels and 30 s dial time; click-to-call auto-answer.\n" +
			"--call-center-licence also gives «Сотрудник КЦ» (autodial) when a seat is free. Reruns continue from the first missing\n" +
			"step. --check only reports readiness. A generated password is printed once; --password-file sets a known one instead.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			for _, raw := range groups {
				n, e := strconv.ParseInt(raw, 10, 64)
				if e != nil || n <= 0 || strconv.FormatInt(n, 10) != raw {
					return exitf(2, "Group ID must be a canonical positive integer")
				}
				in.GroupIDs = append(in.GroupIDs, n)
			}
			in.Email = strings.TrimSpace(in.Email)
			if in.EmployeeID < 0 || (in.EmployeeID == 0 && in.Email == "") {
				return exitf(2, "Pass --employee-id or --email")
			}
			if in.VirtualNumber != "" && !virtualNumberPattern.MatchString(in.VirtualNumber) {
				return exitf(2, "--virtual-number must be 7XXXXXXXXXX")
			}
			if passwordFile != "" {
				if in.Check {
					return exitf(2, "--password-file has no effect with --check")
				}
				pw, e := readPasswordFile(passwordFile)
				if e != nil {
					return e
				}
				in.Password = pw
			}
			if in.DisplayName == "" {
				in.DisplayName = strings.TrimSpace(in.LastName + " " + in.FirstName)
			}
			steps := []string{
				"get.employees", "get.sip_lines", "GET /billing/limit", "GET /common/employee-license",
				"create.employees|update.employees",
				"PUT /common/employee-staff/{id} login, password, app_role_id",
				"PUT /common/employee-license/-1 va[, call_center_employee]",
				"PUT /common/employee-staff/{id} va_settings.is_active",
				"create.sip_lines", "update.employees phone_numbers",
				"PUT /common/employee-staff/{id} va_settings.is_click_to_call_auto_answer_enabled",
			}
			if in.Check {
				steps = []string{"get.employees", "get.sip_lines", "GET /common/employee-staff/{id}", "GET /common/employee-license"}
			}
			if g.DryRun {
				return emit(g, map[string]interface{}{"dry_run": true, "check": in.Check, "steps": steps, "group_ids": in.GroupIDs, "creates_password": !in.Check && in.Password == "", "call_center_licence": in.CallCenterLicence})
			}
			if !in.Check {
				if e := confirm(g, map[string]interface{}{"operation": "staff onboard", "steps": steps}); e != nil {
					return e
				}
			}
			// One confirmation covers the workflow; each write is still sent once.
			forced := *g
			forced.Force = true
			call := func(method string, params map[string]interface{}) (json.RawMessage, error) {
				return rpc(&forced, method, params)
			}
			var cabinet onboardCabinet
			c, e := privateClient(g)
			if e == nil {
				cabinet = portalCabinet{ctx: cmd.Context(), client: c}
			} else if !in.Check {
				return e
			}
			password := generateOperatorPassword
			if in.Password != "" {
				password = func() (string, error) { return in.Password, nil }
			}
			res, e := runOnboard(in, call, cabinet, password)
			if e != nil {
				return e
			}
			return emit(g, res)
		},
	}
	f := cmd.Flags()
	f.Int64Var(&in.EmployeeID, "employee-id", 0, "Complete an existing employee instead of finding/creating by --email")
	f.StringVar(&in.LastName, "last-name", "", "Last name (required to create)")
	f.StringVar(&in.FirstName, "first-name", "", "First name")
	f.StringVar(&in.Email, "email", "", "Email; becomes the softphone login")
	f.StringVar(&in.DisplayName, "display-name", "", "Operator display name (default: last + first name)")
	f.StringArrayVar(&groups, "group-id", nil, "Employee group ID (repeatable; required to create; added, never removed)")
	f.StringVar(&in.VirtualNumber, "virtual-number", "", "Virtual number 7XXXXXXXXXX for a new SIP line")
	f.BoolVar(&in.ResetPassword, "reset-password", false, "Set a new softphone password for an existing login")
	f.StringVar(&passwordFile, "password-file", "", "Private file whose first line (8–64 chars) is the softphone password; never printed")
	f.BoolVar(&in.CallCenterLicence, "call-center-licence", false, "Also give the «Сотрудник КЦ» (autodial) licence when a seat is free")
	f.BoolVar(&in.Check, "check", false, "Only report readiness; no writes")
	return cmd
}
