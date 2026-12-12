package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"uis-cli/internal/config"
	"uis-cli/internal/portal"
	"uis-cli/internal/profile"
)

func newAuthCmd(g *globalFlags) *cobra.Command {
	r := &cobra.Command{Use: "auth", Short: "External credentials and private session lifecycle"}
	for _, action := range []string{"login", "refresh", "status", "logout"} {
		action := action
		c := &cobra.Command{Use: action, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
			name, a, e := profileFor(g)
			if e != nil {
				return e
			}
			surface, _ := cmd.Flags().GetString("surface")
			if surface != "dataapi" && surface != "private" {
				return exitf(2, "surface must be dataapi or private")
			}
			if g.DryRun {
				return emit(g, map[string]interface{}{"account": name, "action": action, "surface": surface})
			}
			switch action {
			case "status":
				s, e := portal.LoadSession(profile.State(name))
				return emit(g, map[string]interface{}{"account": name, "session_present": e == nil, "cabinet_session_present": s.CabinetToken != "", "principal": s.Login, "updated_at": s.UpdatedAt, "sso_session_present": s.SSOToken != "", "sso_expires_at": tokenExpiry(s.SSOToken), "credential_process_configured": len(a.CredentialProcess.Command) > 0, "otp_process_configured": len(a.OTPProcess.Command) > 0, "dataapi_env_present": os.Getenv("UIS_TOKEN") != "", "private_login": "credential_binding_and_authenticated_read"})
			case "logout":
				if e = confirm(g, map[string]interface{}{"logout": name}); e != nil {
					return e
				}
				if surface == "dataapi" {
					path, cfg, err := loadEffectiveConfig(g)
					if err != nil {
						return err
					}
					removed := false
					if !strings.HasSuffix(path, ".toml") && cfg.AccessToken != "" && os.Getenv("UIS_TOKEN") == "" {
						disk, err := config.Load(path)
						if err != nil {
							return err
						}
						if disk.AccessToken != "" {
							disk.AccessToken = ""
							removed = true
							if err = config.Save(path, disk); err != nil {
								return err
							}
						}
					}
					return emit(g, map[string]interface{}{"account": name, "surface": surface, "local_token_removed": removed, "external_credentials_unchanged": true})
				}
				e = os.Remove(filepath.Join(profile.State(name), "session.json"))
				if e != nil && !os.IsNotExist(e) {
					return e
				}
				return emit(g, map[string]interface{}{"account": name, "logged_out": true})
			default:
				if surface == "private" {
					run, binding := refreshPrivateSession, "session_login_and_authenticated_read"
					if action == "login" {
						run, binding = loginPrivateSession, "credential_login_and_authenticated_read"
					}
					if err := run(cmd.Context(), g, name, a); err != nil {
						return err
					}
					return emit(g, map[string]interface{}{"account": name, "surface": "private", "promoted": true, "binding": binding})
				}
				_, effective, err := loadEffectiveConfig(g)
				if err != nil {
					return err
				}
				if effective.AccessToken != "" {
					return emit(g, map[string]interface{}{"account": name, "credential_present": true, "verified": false, "surface": "dataapi"})
				}
				_, e := profile.Resolve(context.Background(), a, "dataapi.access_token")
				if e != nil {
					return exitf(3, "%s", e)
				}
				return emit(g, map[string]interface{}{"account": name, "credential_present": true, "verified": false, "surface": "dataapi"})
			}
		}}
		c.Flags().String("surface", "dataapi", "dataapi or private")
		r.AddCommand(c)
	}
	r.AddCommand(newAuthExportCmd(g))
	return r
}

func tokenExpiry(token string) interface{} {
	if at := portal.TokenExpiry(token); !at.IsZero() {
		return at.Format(time.RFC3339)
	}
	return nil
}

// sessionExportSchema is the document another Medivey system imports.
const sessionExportSchema = "medivey.uis-session-export/v1"

// newAuthExportCmd writes the stored session to a private file. Stdout carries
// only the path and token presence.
func newAuthExportCmd(g *globalFlags) *cobra.Command {
	var out string
	c := &cobra.Command{Use: "export", Short: "Write the stored private session to a 0600 file", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if out == "" || out == "-" {
			return exitf(2, "--out must name a file; the session is never printed")
		}
		name, a, e := profileFor(g)
		if e != nil {
			return e
		}
		s, e := portal.LoadSession(profile.State(name))
		if e != nil || portal.NormalizeLogin(s.Login) != portal.NormalizeLogin(a.ExpectedLogin) {
			return exitf(3, "No private session bound to this account; run %s", privateAuthRecovery)
		}
		summary := map[string]interface{}{"account": name, "out": out, "schema": sessionExportSchema, "sso_session_present": s.SSOToken != "", "sso_expires_at": tokenExpiry(s.SSOToken), "cabinet_session_present": s.CabinetToken != ""}
		if g.DryRun {
			return emit(g, summary)
		}
		b, e := json.Marshal(map[string]interface{}{"schema": sessionExportSchema, "exported_at": time.Now().UTC().Format(time.RFC3339), "login_hint": s.Login, "tokens": map[string]string{"app_token": s.AppToken, "go_token": s.GoToken, "cabinet_token": s.CabinetToken, "sso_token": s.SSOToken}})
		if e != nil {
			return e
		}
		f, e := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if e != nil {
			return exitf(2, "Cannot create --out (it must not exist yet)")
		}
		if _, e = f.Write(b); e != nil {
			f.Close()
			return e
		}
		if e = f.Close(); e != nil {
			return e
		}
		return emit(g, summary)
	}}
	c.Flags().StringVar(&out, "out", "", "new file to write (must not exist)")
	return c
}
