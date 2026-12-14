package cli

import (
	"sort"
	"strconv"

	"github.com/spf13/cobra"
	"uis-cli/internal/portal"
)

func canonicalStaffID(raw string) error {
	n, e := strconv.ParseInt(raw, 10, 64)
	if e != nil || n <= 0 || strconv.FormatInt(n, 10) != raw {
		return exitf(2, "Employee ID must be a canonical positive integer")
	}
	return nil
}

func onOff(flag, v string) (bool, error) {
	switch v {
	case "on":
		return true, nil
	case "off":
		return false, nil
	}
	return false, exitf(2, "--%s must be on or off", flag)
}

func seatsView(seats map[string]*portal.LicenceSeat) map[string]interface{} {
	out := map[string]interface{}{}
	for _, k := range portal.ManagedLicences {
		s := seats[k]
		if s == nil {
			out[k] = nil
			continue
		}
		out[k] = map[string]interface{}{"purchased": s.Total, "used": s.Used, "free": s.Total - s.Used}
	}
	return out
}

// newStaffLicences reads and sets the cabinet licences of one employee.
// Seats are never bought: giving needs a free purchased seat.
func newStaffLicences(g *globalFlags) *cobra.Command {
	root := &cobra.Command{
		Use:   "licences <employee-id>",
		Short: "Licences of one employee (va = «Сотрудник ВАТС», call_center_employee = «Сотрудник КЦ»)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if e := canonicalStaffID(id); e != nil {
				return e
			}
			if g.DryRun {
				return emit(g, portal.Object{"source": "private.cabinet", "method": "GET", "path": "/common/employee-license", "id": id, "mutation": false, "network": false})
			}
			var row portal.EmployeeLicences
			if e := privateRead(cmd.Context(), g, func(c *portal.Client) error {
				var re error
				row, re = c.StaffLicences(cmd.Context(), id)
				return re
			}); e != nil {
				return e
			}
			return emit(g, portal.Object{"source": "private.cabinet", "data": row})
		},
	}
	var va, cc string
	set := &cobra.Command{
		Use:   "set <employee-id>",
		Short: "Give or take va / call_center_employee; giving needs a free purchased seat",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if e := canonicalStaffID(id); e != nil {
				return e
			}
			patch := map[string]bool{}
			for _, f := range []struct{ flag, value, licence string }{{"va", va, "va"}, {"call-center", cc, "call_center_employee"}} {
				if f.value == "" {
					continue
				}
				v, e := onOff(f.flag, f.value)
				if e != nil {
					return e
				}
				patch[f.licence] = v
			}
			if len(patch) == 0 {
				return exitf(2, "Pass --va and/or --call-center (on|off)")
			}
			fields := []string{}
			for k := range patch {
				fields = append(fields, k)
			}
			sort.Strings(fields)
			plan := portal.Object{"source": "private.cabinet", "method": "PUT", "path": "/common/employee-license/-1", "id": id, "mutation": true, "network": false, "payload_fields": fields, "licences": patch, "seat_check": "/billing/limit", "read_back": true}
			if g.DryRun {
				return emit(g, plan)
			}
			if e := confirm(g, plan); e != nil {
				return e
			}
			// Writes never refresh or replay; keep outcome_unknown semantics.
			c, e := privateClient(g)
			if e != nil {
				return e
			}
			changed, row, e := c.StaffSetLicences(cmd.Context(), id, patch)
			if e != nil {
				return operationError(e)
			}
			return emit(g, portal.Object{"source": "private.cabinet", "data": portal.Object{"id": id, "verified": true, "changed": changed, "licences": row.Licences}})
		},
	}
	set.Flags().StringVar(&va, "va", "", "«Сотрудник ВАТС» (telephony): on|off")
	set.Flags().StringVar(&cc, "call-center", "", "«Сотрудник КЦ» (autodial): on|off")
	root.AddCommand(set)
	return root
}

// newStaffLimits shows purchased vs used seats; billing counts purchased seats.
func newStaffLimits(g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "limits",
		Short: "Purchased and used seats of va and call_center_employee",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if g.DryRun {
				return emit(g, portal.Object{"source": "private.cabinet", "method": "GET", "path": "/billing/limit", "mutation": false, "network": false})
			}
			var seats map[string]*portal.LicenceSeat
			if e := privateRead(cmd.Context(), g, func(c *portal.Client) error {
				var re error
				seats, re = c.StaffLicenceSeats(cmd.Context())
				return re
			}); e != nil {
				return e
			}
			return emit(g, portal.Object{"source": "private.cabinet", "data": seatsView(seats)})
		},
	}
}
