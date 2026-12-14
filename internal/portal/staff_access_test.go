package portal

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// fakeAccessCabinet models the observed cabinet (2026-12-14): a card save
// without app_role_id clears the role, credentials create the cabinet user,
// telephony stays off without the `va` licence, and seats are counted.
type fakeAccessCabinet struct {
	t        *testing.T
	card     Object
	licences map[string]bool
	seats    map[string][2]int64 // licence limit type -> purchased, used
	puts     []Object
	putPaths []string
	limitGET int
}

func newFakeAccessCabinet(t *testing.T, card string) *fakeAccessCabinet {
	var o Object
	d := json.NewDecoder(strings.NewReader(staffEmployeeFixture(t, card)))
	d.UseNumber()
	if err := d.Decode(&o); err != nil {
		t.Fatal(err)
	}
	return &fakeAccessCabinet{t: t, card: o,
		licences: map[string]bool{"va": false, "call_center_employee": false, "call_center_manager": true},
		seats:    map[string][2]int64{"max_va_employee": {20, 19}, "max_call_center_employee": {15, 15}},
	}
}

func (f *fakeAccessCabinet) client() *Client {
	return staffFixtureClient(f.t, f.serve)
}

func (f *fakeAccessCabinet) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/common/employee-staff/11":
		json.NewEncoder(w).Encode(f.card)
	case r.Method == http.MethodGet && r.URL.Path == "/common/employee-license":
		json.NewEncoder(w).Encode([]Object{{"id": 11, "name": "Synthetic Operator", "licenses": f.licences}, {"id": 12, "licenses": map[string]bool{"va": true, "call_center_employee": true}}})
	case r.Method == http.MethodGet && r.URL.Path == "/billing/limit":
		f.limitGET++
		rows := []Object{}
		for kind, v := range f.seats {
			rows = append(rows, Object{"physical_limit_type": kind, "value": v[0], "real_value": v[1]})
		}
		json.NewEncoder(w).Encode(rows)
	case r.Method == http.MethodPut:
		var sent Object
		d := json.NewDecoder(r.Body)
		d.UseNumber()
		if err := d.Decode(&sent); err != nil {
			f.t.Fatal(err)
		}
		f.puts = append(f.puts, sent)
		f.putPaths = append(f.putPaths, r.URL.Path)
		if r.URL.Path == "/common/employee-license/-1" {
			row := sent["data"].([]interface{})[0].(map[string]interface{})
			for k, v := range row["licenses"].(map[string]interface{}) {
				f.licences[k] = v.(bool)
			}
			io.WriteString(w, `{}`)
			return
		}
		for k, v := range sent {
			switch k {
			case "password", "is_checked":
			case "login":
				f.card["login"] = v
				f.card["user_id"] = json.Number("5001")
			case "va_settings":
				va := v.(map[string]interface{})
				current, _ := f.card["va_settings"].(map[string]interface{})
				if va["is_active"] == true && current["is_active"] != true && !f.licences["va"] {
					va["is_active"] = false
				}
				f.card[k] = va
			default:
				f.card[k] = v
			}
		}
		if _, ok := sent["app_role_id"]; !ok {
			f.card["app_role_id"] = nil
		}
		io.WriteString(w, `{}`)
	default:
		f.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(500)
	}
}

func TestStaffSetCredentialsKeepsRoleOrGivesOperatorRole(t *testing.T) {
	for _, tc := range []struct {
		name, card, wantRole string
	}{
		{"keeps the current role", `{"id":11,"app_role_id":51,"login":null,"user_id":null,"va_settings":{"is_active":true}}`, "51"},
		{"gives the operator role to a card without one", `{"id":11,"app_role_id":null,"login":null,"user_id":null,"va_settings":{"is_active":true}}`, "230008"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAccessCabinet(t, tc.card)
			if err := f.client().StaffSetCredentials(context.Background(), "11", "op@example.test", "Secret123pass"); err != nil {
				t.Fatal(err)
			}
			if len(f.puts) != 1 {
				t.Fatalf("puts = %d", len(f.puts))
			}
			sent := f.puts[0]
			if sent["login"] != "op@example.test" || sent["password"] != "Secret123pass" || sent["is_checked"] != false || staffScalarID(sent["app_role_id"]) != tc.wantRole {
				t.Fatalf("credentials DTO = %v", sent)
			}
			card := cardOf(f.card)
			if card.Login != "op@example.test" || !card.HasUser || card.AppRoleID != tc.wantRole {
				t.Fatalf("card after = %+v", card)
			}
		})
	}
}

func TestStaffSetCredentialsUnconfirmedLoginIsOutcomeUnknown(t *testing.T) {
	f := newFakeAccessCabinet(t, `{"id":11,"app_role_id":51,"login":null,"user_id":null,"va_settings":{"is_active":true}}`)
	c := staffFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			// Acknowledged, but the cabinet created no user.
			f.puts = append(f.puts, Object{})
			io.WriteString(w, `{}`)
			return
		}
		f.serve(w, r)
	})
	err := c.StaffSetCredentials(context.Background(), "11", "op@example.test", "Secret123pass")
	assertStaffCode(t, err, 9)
	if len(f.puts) != 1 {
		t.Fatalf("credentials resent: %d", len(f.puts))
	}
	assertStaffCode(t, c.StaffSetCredentials(context.Background(), "11", "op@example.test", "short"), 2)
	// Length is in characters: 40 Cyrillic letters (80 bytes) pass validation and reach the save.
	puts := len(f.puts)
	assertStaffCode(t, c.StaffSetCredentials(context.Background(), "11", "op@example.test", strings.Repeat("ж", 40)), 9)
	if len(f.puts) != puts+1 {
		t.Fatal("a valid non-ASCII password was refused before the save")
	}
}

func TestStaffActivateTelephonyNeedsTheVALicence(t *testing.T) {
	f := newFakeAccessCabinet(t, `{"id":11,"app_role_id":51,"va_settings":{"is_active":false,"forward_rule":null}}`)
	c := f.client()
	_, err := c.StaffActivateTelephony(context.Background(), "11")
	assertStaffCode(t, err, 6)

	f.licences["va"] = true
	changed, err := c.StaffActivateTelephony(context.Background(), "11")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	va := f.puts[len(f.puts)-1]["va_settings"].(map[string]interface{})
	if va["is_active"] != true || va["forward_rule"] != "by_priority" || staffScalarID(f.puts[len(f.puts)-1]["app_role_id"]) != "51" {
		t.Fatalf("telephony DTO = %v", f.puts[len(f.puts)-1])
	}
	puts := len(f.puts)
	if changed, err := c.StaffActivateTelephony(context.Background(), "11"); err != nil || changed || len(f.puts) != puts {
		t.Fatal("active telephony must be a no-op without a write")
	}
}

func TestStaffSetLicencesChecksSeatsOnlyWhenGiving(t *testing.T) {
	f := newFakeAccessCabinet(t, `{"id":11,"va_settings":{"is_active":false}}`)
	c := f.client()

	// call_center_employee: 15 of 15 used. Refused before any write.
	_, _, err := c.StaffSetLicences(context.Background(), "11", map[string]bool{"va": true, "call_center_employee": true})
	assertStaffCode(t, err, 7)
	if len(f.puts) != 0 {
		t.Fatal("no-seat refusal wrote")
	}

	changed, row, err := c.StaffSetLicences(context.Background(), "11", map[string]bool{"va": true})
	if err != nil || !changed || !row.Licences["va"] {
		t.Fatalf("give va: changed=%v row=%+v err=%v", changed, row, err)
	}
	if f.putPaths[0] != "/common/employee-license/-1" {
		t.Fatalf("path = %s", f.putPaths[0])
	}
	// The full flag map is resent: other licences stay as they were.
	sent, _ := json.Marshal(f.puts[0])
	if string(sent) != `{"data":[{"id":11,"licenses":{"call_center_employee":false,"call_center_manager":true,"va":true}}]}` {
		t.Fatalf("licence DTO = %s", sent)
	}

	limitReads := f.limitGET
	if _, _, err := c.StaffSetLicences(context.Background(), "11", map[string]bool{"va": false}); err != nil {
		t.Fatal(err)
	}
	if f.limitGET != limitReads {
		t.Fatal("taking a licence must not need a seat")
	}
	if changed, _, err := c.StaffSetLicences(context.Background(), "11", map[string]bool{"va": false}); err != nil || changed {
		t.Fatal("unchanged licences must be a verified no-op")
	}
	_, _, err = c.StaffSetLicences(context.Background(), "11", map[string]bool{"omni": true})
	assertStaffCode(t, err, 2)
}

func TestStaffLicenceSeatsReadPurchasedAndUsed(t *testing.T) {
	f := newFakeAccessCabinet(t, `{"id":11,"va_settings":{}}`)
	seats, err := f.client().StaffLicenceSeats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if *seats["va"] != (LicenceSeat{Total: 20, Used: 19}) || !seats["va"].Free() || seats["call_center_employee"].Free() {
		t.Fatalf("seats = %+v %+v", seats["va"], seats["call_center_employee"])
	}
	delete(f.seats, "max_va_employee")
	if seats, _ = f.client().StaffLicenceSeats(context.Background()); seats["va"] != nil || seats["va"].Free() {
		t.Fatal("a missing pool has no free seat")
	}
}
