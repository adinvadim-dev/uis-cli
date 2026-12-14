package portal

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"
)

// Workplace access lives only in the cabinet: the card login/password, the
// cabinet role, telephony activation and the paid licences. The Data API
// `operator` block mirrors the login only on accounts with the «Консультант»
// component; without it UIS refuses the whole call (parameter_component_disabled).

// OperatorAppRoleID is the cabinet role «Оператор» every configured call-centre
// operator of the observed account carries; given only to cards without a role.
const OperatorAppRoleID = 230008

const (
	licencePath      = "/common/employee-license"
	billingLimitPath = "/billing/limit"
)

// ManagedLicences are the licences a softphone operator needs: telephony
// («Сотрудник ВАТС») and the call-centre seat («Сотрудник КЦ», autodial).
var ManagedLicences = []string{"va", "call_center_employee"}

var licenceLimit = map[string]string{"va": "max_va_employee", "call_center_employee": "max_call_center_employee"}

// EmployeeCard is the workplace-access part of a cabinet employee card.
type EmployeeCard struct {
	Active                bool   `json:"telephony_active"`
	ClickToCallAutoAnswer bool   `json:"click_to_call_auto_answer"`
	Login                 string `json:"-"`
	HasUser               bool   `json:"has_user"`
	AppRoleID             string `json:"app_role_id,omitempty"`
}

// LicenceSeat is one purchased licence pool: Total is what is billed.
type LicenceSeat struct {
	Total int64 `json:"purchased"`
	Used  int64 `json:"used"`
}

// Free reports whether one more employee can get this licence without buying.
func (s *LicenceSeat) Free() bool { return s != nil && s.Used < s.Total }

func cardOf(o Object) EmployeeCard {
	va, _ := o["va_settings"].(map[string]interface{})
	login, _ := o["login"].(string)
	return EmployeeCard{
		Active:                va["is_active"] == true,
		ClickToCallAutoAnswer: va["is_click_to_call_auto_answer_enabled"] == true,
		Login:                 login,
		HasUser:               o["user_id"] != nil,
		AppRoleID:             staffScalarID(o["app_role_id"]),
	}
}

// StaffCard reads the workplace access of one employee card.
func (c *Client) StaffCard(ctx context.Context, id string) (EmployeeCard, error) {
	o, e := c.staffRaw(ctx, "employees", id)
	if e != nil {
		return EmployeeCard{}, e
	}
	return cardOf(o), nil
}

func jsonSnapshot(o Object) (Object, error) {
	b, _ := json.Marshal(o)
	var out Object
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(&out) != nil {
		return nil, staffError(7, "snapshot")
	}
	return out, nil
}

// saveCard sends one full-form card save: the fresh writable DTO with va
// fields and top-level fields applied. Never resends; a read-back that does not
// confirm the change, or shows anything else moved, is outcome_unknown (9).
// resource "softphone" compares va_settings without the changed keys.
func (c *Client) saveCard(ctx context.Context, id string, before Object, resource string, top, va Object, confirmed func(after Object) bool) (Object, error) {
	for k, v := range before {
		if _, known := staffNestedFields[k]; known && !reflect.DeepEqual(v, staffWritableValue(k, v)) {
			return nil, staffError(7, "write_schema")
		}
	}
	original, e := jsonSnapshot(before)
	if e != nil {
		return nil, e
	}
	dto := staffWriteDTO("employees", before)
	if len(va) > 0 {
		settings, ok := dto["va_settings"].(Object)
		if !ok {
			return nil, staffError(7, "softphone_schema")
		}
		for k, v := range va {
			settings[k] = v
		}
	}
	for k, v := range top {
		dto[k] = v
	}
	b, e := json.Marshal(dto)
	if e != nil {
		return nil, staffError(2, "payload")
	}
	_, dispatchErr := c.request(ctx, "PUT", staffPaths["employees"]+"/"+url.PathEscape(id), nil, bytes.NewReader(b), "application/json", false)
	if pe, ok := dispatchErr.(*Error); ok && pe.Code != 9 {
		return nil, dispatchErr
	}
	reconcile, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	after, e := c.staffRaw(reconcile, "employees", id)
	if e != nil {
		return nil, staffError(9, "card_reconciliation")
	}
	patch := Object{}
	for k, v := range top {
		patch[k] = v
	}
	if resource == "softphone" {
		patch = va
	}
	if !confirmed(after) || !staffPreserved(resource, original, after, patch) {
		return after, staffError(9, "card_reconciliation")
	}
	return after, nil
}

// StaffSetCredentials sets the workplace login and password of one card (the
// UIS Softphone, РМО and UIS Mobile sign in with them). It keeps the current
// role, or gives OperatorAppRoleID to a card without one, and does not ask the
// employee to confirm the email. Verified by read-back: login, a cabinet user
// behind it and the role.
func (c *Client) StaffSetCredentials(ctx context.Context, id, login, password string) error {
	if !staffID(id) {
		return staffError(2, "target")
	}
	// Characters, as the CLI password file and Medivey count them.
	if n := utf8.RuneCountInString(password); login == "" || n < 8 || n > 64 {
		return staffError(2, "credentials")
	}
	if e := c.preflight(ctx); e != nil {
		return e
	}
	before, e := c.staffRaw(ctx, "employees", id)
	if e != nil {
		return e
	}
	role := before["app_role_id"]
	if staffScalarID(role) == "" {
		role = json.Number(strconv.Itoa(OperatorAppRoleID))
	}
	want := staffScalarID(role)
	top := Object{"login": login, "password": password, "app_role_id": role, "is_checked": false}
	_, e = c.saveCard(ctx, id, before, "employees", top, nil, func(after Object) bool {
		card := cardOf(after)
		return card.Login == login && card.HasUser && card.AppRoleID == want
	})
	return e
}

// StaffActivateTelephony turns the card telephony block on, as the editor does.
// UIS keeps it off until the employee holds the `va` licence: that read-back is
// a known refusal (6, staff_telephony_inactive), not an unknown outcome.
func (c *Client) StaffActivateTelephony(ctx context.Context, id string) (bool, error) {
	if !staffID(id) {
		return false, staffError(2, "target")
	}
	if e := c.preflight(ctx); e != nil {
		return false, e
	}
	before, e := c.staffRaw(ctx, "employees", id)
	if e != nil {
		return false, e
	}
	if cardOf(before).Active {
		return false, nil
	}
	va, _ := before["va_settings"].(map[string]interface{})
	rule := va["forward_rule"]
	if rule == nil {
		rule = "by_priority"
	}
	after, e := c.saveCard(ctx, id, before, "softphone", nil, Object{"is_active": true, "forward_rule": rule}, func(after Object) bool {
		return cardOf(after).Active
	})
	if e != nil && after != nil && !cardOf(after).Active {
		return false, staffError(6, "telephony_inactive")
	}
	return e == nil, e
}

// EmployeeLicences is one row of the cabinet «Лицензии» table.
type EmployeeLicences struct {
	EmployeeID string          `json:"employee_id"`
	Name       string          `json:"name,omitempty"`
	Licences   map[string]bool `json:"licences"`
}

func (c *Client) licenceRows(ctx context.Context) ([]EmployeeLicences, error) {
	v, e := c.request(ctx, "GET", licencePath, nil, nil, "", false)
	if e != nil {
		return nil, e
	}
	rows, e := Rows(v)
	if e != nil {
		return nil, e
	}
	out := make([]EmployeeLicences, 0, len(rows))
	for _, r := range rows {
		flags, ok := r["licenses"].(map[string]interface{})
		if !ok || !staffID(ID(r)) {
			return nil, staffError(7, "licence_schema")
		}
		row := EmployeeLicences{EmployeeID: ID(r), Licences: map[string]bool{}}
		row.Name, _ = r["name"].(string)
		for k, v := range flags {
			b, ok := v.(bool)
			if !ok {
				return nil, staffError(7, "licence_schema")
			}
			row.Licences[k] = b
		}
		for _, k := range ManagedLicences {
			if _, ok := row.Licences[k]; !ok {
				return nil, staffError(7, "licence_schema")
			}
		}
		out = append(out, row)
	}
	return out, nil
}

func findLicences(rows []EmployeeLicences, id string) *EmployeeLicences {
	for i := range rows {
		if rows[i].EmployeeID == id {
			return &rows[i]
		}
	}
	return nil
}

// StaffLicences reads every licence flag of one employee.
func (c *Client) StaffLicences(ctx context.Context, id string) (EmployeeLicences, error) {
	if !staffID(id) {
		return EmployeeLicences{}, staffError(2, "target")
	}
	rows, e := c.licenceRows(ctx)
	if e != nil {
		return EmployeeLicences{}, e
	}
	row := findLicences(rows, id)
	if row == nil {
		return EmployeeLicences{}, staffError(5, "licence_row")
	}
	return *row, nil
}

// StaffLicenceSeats reads purchased (`value`) and used (`real_value`) seats of
// the managed licences. A missing pool is nil: no seat can be given from it.
func (c *Client) StaffLicenceSeats(ctx context.Context) (map[string]*LicenceSeat, error) {
	v, e := c.request(ctx, "GET", billingLimitPath, nil, nil, "", false)
	if e != nil {
		return nil, e
	}
	if o, ok := v.(map[string]interface{}); ok {
		v = o["data"]
	}
	rows, ok := v.([]interface{})
	if !ok {
		return nil, staffError(7, "limit_schema")
	}
	out := map[string]*LicenceSeat{}
	for _, licence := range ManagedLicences {
		out[licence] = nil
		for _, x := range rows {
			r, _ := x.(map[string]interface{})
			if r == nil || r["physical_limit_type"] != licenceLimit[licence] {
				continue
			}
			total, e1 := strconv.ParseInt(staffScalarID(r["value"]), 10, 64)
			used, e2 := strconv.ParseInt(staffScalarID(r["real_value"]), 10, 64)
			if e1 == nil && e2 == nil {
				out[licence] = &LicenceSeat{Total: total, Used: used}
			}
		}
	}
	return out, nil
}

// StaffSetLicences gives or takes managed licences of one employee, as the
// cabinet «Лицензии» dialog does: one PUT with the employee's full flag map,
// verified by read-back. Giving needs a free purchased seat (7, staff_no_seat,
// before any write): seats are never bought here, that changes the bill.
// Reassigning within the purchased count is free.
func (c *Client) StaffSetLicences(ctx context.Context, id string, patch map[string]bool) (bool, EmployeeLicences, error) {
	if !staffID(id) {
		return false, EmployeeLicences{}, staffError(2, "target")
	}
	if len(patch) == 0 {
		return false, EmployeeLicences{}, staffError(2, "empty_patch")
	}
	for k := range patch {
		if _, ok := licenceLimit[k]; !ok {
			return false, EmployeeLicences{}, staffError(2, "unsupported_field")
		}
	}
	if e := c.preflight(ctx); e != nil {
		return false, EmployeeLicences{}, e
	}
	current, e := c.StaffLicences(ctx, id)
	if e != nil {
		return false, EmployeeLicences{}, e
	}
	pending := []string{}
	for k, v := range patch {
		if current.Licences[k] != v {
			pending = append(pending, k)
		}
	}
	if len(pending) == 0 {
		return false, current, nil
	}
	sort.Strings(pending)
	for _, k := range pending {
		if patch[k] {
			seats, e := c.StaffLicenceSeats(ctx)
			if e != nil {
				return false, current, e
			}
			for _, k := range pending {
				if patch[k] && !seats[k].Free() {
					return false, current, staffError(7, "no_seat")
				}
			}
			break
		}
	}
	next := map[string]bool{}
	for k, v := range current.Licences {
		next[k] = v
	}
	for _, k := range pending {
		next[k] = patch[k]
	}
	body, _ := json.Marshal(Object{"data": []Object{{"id": json.Number(id), "licenses": next}}})
	_, dispatchErr := c.request(ctx, "PUT", licencePath+"/-1", nil, bytes.NewReader(body), "application/json", false)
	if pe, ok := dispatchErr.(*Error); ok && pe.Code != 9 {
		return false, current, dispatchErr
	}
	reconcile, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	saved, e := c.StaffLicences(reconcile, id)
	if e != nil || !reflect.DeepEqual(saved.Licences, next) {
		return false, current, staffError(9, "licence_reconciliation")
	}
	return true, saved, nil
}
