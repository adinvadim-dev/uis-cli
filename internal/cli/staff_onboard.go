package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"uis-cli/internal/portal"
)

// Softphone onboarding standard, reverse-engineered on 2026-12-14 from the
// operators already working in the UIS Softphone (Data API employees/SIP lines
// and cabinet softphone cards). The Softphone, web RMO and UIS Mobile sign in
// with the operator workplace login/password; the first SIP line of the
// employee registers after sign-in. Click-to-call auto-answer was on for 16 of
// 17 operators; hiding numbers, outgoing auto-answer and multiterminal vary
// per operator and are never touched here.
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
	SkipCabinet   bool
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
	Operator       map[string]any `json:"operator"`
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
	Ready             bool           `json:"ready"`
	Actions           []string       `json:"actions"`
	Checks            []onboardCheck `json:"checks"`
	Warnings          []string       `json:"warnings"`
}

// onboardRPC calls one Data API method; writes are dispatched once.
type onboardRPC func(method string, params map[string]interface{}) (json.RawMessage, error)

// onboardCabinet reads/sets the cabinet softphone card. Nil skips the step.
type onboardCabinet interface {
	ClickToCall(employeeID int64) (active bool, enabled bool, err error)
	EnableClickToCall(employeeID int64) error
}

func operatorLogin(e *onboardEmployee) string {
	if e == nil || e.Operator == nil {
		return ""
	}
	s, _ := e.Operator["operator_login"].(string)
	return s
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

func operatorBlock(login, displayName, password string) map[string]interface{} {
	return map[string]interface{}{
		"operator_login":                   login,
		"operator_password":                password,
		"operator_display_name":            displayName,
		"operator_chat_enabled":            false,
		"operator_offline_message_enabled": false,
		"operator_invite_to_chat_enabled":  false,
	}
}

// runOnboard creates or completes one employee. Every step derives from a fresh
// read, so a rerun continues from the first missing step; nothing is deleted.
// An employee created by an earlier run is found again by its login.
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

func runOnboardSteps(in onboardInput, call onboardRPC, cabinet onboardCabinet, password func() (string, error)) (onboardResult, error) {
	res := onboardResult{Actions: []string{}, Warnings: []string{}}
	var emp *onboardEmployee
	if in.EmployeeID > 0 {
		rows, e := onboardReadEmployee(call, "id", in.EmployeeID)
		if e != nil {
			return res, e
		}
		if len(rows) != 1 {
			return res, exitf(5, "Employee %d not found", in.EmployeeID)
		}
		emp = &rows[0]
	} else {
		rows, e := onboardReadEmployee(call, "login", in.Email)
		if e != nil {
			return res, e
		}
		if len(rows) > 1 {
			return res, exitf(2, "Several employees have this login; pass --employee-id")
		}
		if len(rows) == 1 {
			emp = &rows[0]
		}
	}

	var line *onboardSIPLine
	if emp != nil {
		var e error
		if line, e = onboardReadLine(call, emp.ID); e != nil {
			return res, e
		}
	}

	if !in.Check {
		if emp == nil {
			if in.LastName == "" || in.Email == "" || len(in.GroupIDs) == 0 {
				return res, exitf(2, "--last-name, --email and --group-id are required to create an employee")
			}
			pw, e := password()
			if e != nil {
				return res, exitf(1, "Cannot generate a password")
			}
			p := callProfile()
			p["last_name"] = in.LastName
			if in.FirstName != "" {
				p["first_name"] = in.FirstName
			}
			p["email"] = in.Email
			p["status"] = "available"
			p["groups"] = in.GroupIDs
			p["operator"] = operatorBlock(in.Email, in.DisplayName, pw)
			// Recorded before the write: an ambiguous create still points to --reset-password.
			res.SoftphonePassword = pw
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
			if operatorLogin(emp) == "" || in.ResetPassword {
				login := operatorLogin(emp)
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
				name := in.DisplayName
				if name == "" {
					name = emp.FullName
				}
				res.SoftphonePassword = pw
				if _, e := call("update.employees", map[string]interface{}{"id": emp.ID, "operator": operatorBlock(login, name, pw)}); e != nil {
					return res, e
				}
				res.Actions = append(res.Actions, "set_operator_credentials")
			}
		}

		if line == nil {
			if !virtualNumberPattern.MatchString(in.VirtualNumber) {
				return res, exitf(2, "--virtual-number 7XXXXXXXXXX is required: the employee has no SIP line")
			}
			if _, e := call("create.sip_lines", map[string]interface{}{"employee_id": emp.ID, "virtual_phone_number": in.VirtualNumber}); e != nil {
				return res, e
			}
			res.Actions = append(res.Actions, "create_sip_line")
			var e error
			if line, e = onboardReadLine(call, emp.ID); e != nil || line == nil {
				return res, exitf(9, "Created SIP line is not listed yet; rerun to continue")
			}
			if rows, e := onboardReadEmployee(call, "id", emp.ID); e == nil && len(rows) == 1 {
				emp = &rows[0]
			}
		}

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
	}

	if emp != nil && len(res.Actions) > 0 {
		if rows, e := onboardReadEmployee(call, "id", emp.ID); e == nil && len(rows) == 1 {
			emp = &rows[0]
		}
	}

	// Checks reflect the final state; the cabinet step is last and non-fatal.
	push := func(key string, ok bool, detail string) {
		res.Checks = append(res.Checks, onboardCheck{Key: key, OK: ok, Detail: detail})
	}
	push("employee", emp != nil, "")
	if emp != nil {
		res.EmployeeID = emp.ID
		res.SoftphoneLogin = operatorLogin(emp)
		push("groups", len(missingGroups(emp, in.GroupIDs)) == 0, "")
		push("calls", callProfileOK(emp), "")
		push("operator_login", res.SoftphoneLogin != "", "")
	}
	push("sip_line", line != nil && line.Status == "active" && (line.Type == "" || line.Type == "in_out"), "")
	push("phone_params", emp != nil && line != nil && phoneOK(emp, line), "")
	if line != nil {
		res.SIPLineID, res.SIPLogin, res.VirtualNumber = line.ID, line.PhoneNumber, line.VirtualNumber
	}
	if cabinet != nil && emp != nil {
		active, enabled, e := cabinet.ClickToCall(emp.ID)
		switch {
		case e != nil:
			res.Warnings = append(res.Warnings, "click-to-call auto-answer: cabinet unavailable")
		case !enabled && !active:
			res.Warnings = append(res.Warnings, "click-to-call auto-answer: telephony is inactive in the cabinet card")
		case !enabled && !in.Check:
			if e := cabinet.EnableClickToCall(emp.ID); e != nil {
				res.Warnings = append(res.Warnings, "click-to-call auto-answer: "+e.Error())
			} else {
				enabled = true
				res.Actions = append(res.Actions, "enable_click_to_call_auto_answer")
			}
		}
		push("click_to_call", enabled, "")
	}
	if line != nil {
		push("registration", strings.EqualFold(line.PhysicalState, "Зарегистрирован") || strings.EqualFold(line.PhysicalState, "registered"), line.PhysicalState)
	}
	res.Ready = true
	for _, c := range res.Checks {
		if c.Key != "registration" && !c.OK {
			res.Ready = false
		}
	}
	return res, nil
}

type portalCabinet struct {
	ctx    context.Context
	client *portal.Client
}

func (p portalCabinet) ClickToCall(id int64) (bool, bool, error) {
	v, e := p.client.StaffSoftphoneState(p.ctx, strconv.FormatInt(id, 10))
	if e != nil {
		return false, false, e
	}
	return v.Active, v.ClickToCallAutoAnswer, nil
}

func (p portalCabinet) EnableClickToCall(id int64) error {
	_, e := p.client.StaffUpdate(p.ctx, "softphone", strconv.FormatInt(id, 10), portal.Object{"is_click_to_call_auto_answer_enabled": true})
	return operationError(e)
}

func newStaffOnboard(g *globalFlags) *cobra.Command {
	var in onboardInput
	var groups []string
	cmd := &cobra.Command{
		Use:   "onboard",
		Short: "Create or complete an employee for the UIS Softphone (Data API + cabinet softphone card)",
		Long: "Creates the employee with every call type and full recording, operator (softphone) login = email and a generated password,\n" +
			"an in_out SIP line on --virtual-number with 2 channels and 30 s dial time, and turns on click-to-call auto-answer in the\n" +
			"cabinet card. Reruns continue from the first missing step. --check only reports readiness. The password is printed once.",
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
			if in.DisplayName == "" {
				in.DisplayName = strings.TrimSpace(in.LastName + " " + in.FirstName)
			}
			steps := []string{"get.employees", "get.sip_lines", "create.employees|update.employees", "create.sip_lines", "update.employees phone_numbers", "PUT /common/employee-staff/{id} va_settings.is_click_to_call_auto_answer_enabled"}
			if in.Check {
				steps = []string{"get.employees", "get.sip_lines", "GET /common/employee-staff/{id}"}
			}
			if g.DryRun {
				return emit(g, map[string]interface{}{"dry_run": true, "check": in.Check, "steps": steps, "group_ids": in.GroupIDs, "creates_password": !in.Check})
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
			if !in.SkipCabinet {
				if c, e := privateClient(g); e == nil {
					cabinet = portalCabinet{ctx: cmd.Context(), client: c}
				}
			}
			res, e := runOnboard(in, call, cabinet, generateOperatorPassword)
			if e != nil {
				return e
			}
			if cabinet == nil && !in.SkipCabinet {
				res.Warnings = append(res.Warnings, "click-to-call auto-answer: private session unavailable; run "+privateAuthRecovery)
				res.Ready = false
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
	f.BoolVar(&in.ResetPassword, "reset-password", false, "Issue a new softphone password for an existing login")
	f.BoolVar(&in.Check, "check", false, "Only report readiness; no writes")
	f.BoolVar(&in.SkipCabinet, "skip-cabinet", false, "Do not read or change the cabinet softphone card")
	return cmd
}
