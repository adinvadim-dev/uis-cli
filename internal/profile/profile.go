// Package profile owns non-secret profiles and lazy external credentials.
package profile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"github.com/pelletier/go-toml/v2"
)

type Account struct {
	Alias              string `toml:"alias"`
	ExpectedLogin      string `toml:"expected_login"`
	ExpectedCustomerID string `toml:"expected_customer_id,omitempty"`
	CredentialProcess  struct {
		Command []string `toml:"command"`
	} `toml:"credential_process"`
	// OTPProcess prints the one-time login code UIS sends by mail or SMS.
	OTPProcess struct {
		Command []string `toml:"command,omitempty"`
	} `toml:"otp_process,omitempty"`
}
type Config struct {
	DefaultAccount string             `toml:"default_account"`
	Accounts       map[string]Account `toml:"accounts"`
}

var ValidName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func Path() string {
	if p := os.Getenv("UIS_CONFIG"); p != "" {
		return p
	}
	p := os.Getenv("XDG_CONFIG_HOME")
	if p == "" {
		h, _ := os.UserHomeDir()
		p = filepath.Join(h, ".config")
	}
	return filepath.Join(p, "uis", "config.toml")
}
func Load(path string) (Config, error) {
	c := Config{Accounts: map[string]Account{}}
	b, e := os.ReadFile(path)
	if errors.Is(e, os.ErrNotExist) {
		return c, nil
	}
	if e != nil {
		return c, e
	}
	e = toml.Unmarshal(b, &c)
	return c, e
}
func Save(path string, c Config) error {
	b, e := toml.Marshal(c)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".profile-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}
func Select(c Config, name string) (string, Account, error) {
	if name == "" {
		name = os.Getenv("UIS_ACCOUNT")
	}
	if name == "" {
		name = c.DefaultAccount
	}
	if name == "" {
		name = "default"
	}
	if !ValidName.MatchString(name) {
		return "", Account{}, errors.New("invalid account name")
	}
	a := c.Accounts[name]
	return name, a, nil
}
func State(name string) string {
	p := os.Getenv("XDG_STATE_HOME")
	if p == "" {
		h, _ := os.UserHomeDir()
		p = filepath.Join(h, ".local", "state")
	}
	return filepath.Join(p, "uis", "accounts", name)
}

type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 65536 {
		return 0, errors.New("credential output too large")
	}
	return b.Buffer.Write(p)
}
func Resolve(ctx context.Context, a Account, fields ...string) (map[string]string, error) {
	return ResolveWithOptional(ctx, a, fields, nil)
}

var otpCode = regexp.MustCompile(`^[0-9]{4,10}$`)

// otpWait bounds the helper, which waits for the message to arrive.
const otpWait = 2 * time.Minute

// ResolveOTP runs otp_process. The helper gets UIS_OTP_SINCE (RFC 3339, UTC) and
// UIS_OTP_CHANNEL and must ignore messages sent before UIS_OTP_SINCE.
func ResolveOTP(ctx context.Context, a Account, since time.Time, channel string) (string, error) {
	argv := a.OTPProcess.Command
	if len(argv) == 0 || len(argv) > 64 {
		return "", errors.New("configure otp_process for the one-time login code")
	}
	ctx, cancel := context.WithTimeout(ctx, otpWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "UIS_OTP_SINCE="+since.UTC().Format(time.RFC3339), "UIS_OTP_CHANNEL="+channel)
	var b limitedBuffer
	cmd.Stdout = &b
	cmd.Stderr = io.Discard
	if cmd.Run() != nil {
		return "", errors.New("otp_process failed (output suppressed)")
	}
	var doc struct {
		Schema string `json:"schemaVersion"`
		Code   string `json:"code"`
	}
	if json.Unmarshal(b.Bytes(), &doc) != nil || doc.Schema != "uis.otp-process/v1" || !otpCode.MatchString(doc.Code) {
		return "", errors.New("invalid otp_process document")
	}
	return doc.Code, nil
}

// ResolveWithOptional reads one document. Missing or invalid optional fields
// are omitted so a caller can require them only when its flow needs them.
func ResolveWithOptional(ctx context.Context, a Account, required, optional []string) (map[string]string, error) {
	out := map[string]string{}
	need := false
	for _, f := range required {
		if f == "dataapi.access_token" && os.Getenv("UIS_TOKEN") != "" {
			out[f] = os.Getenv("UIS_TOKEN")
		} else {
			need = true
		}
	}
	if !need && len(optional) == 0 {
		return out, nil
	}
	argv := a.CredentialProcess.Command
	if len(argv) == 0 || len(argv) > 64 {
		return nil, errors.New("configure credential_process for required credentials")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var b limitedBuffer
	cmd.Stdout = &b
	cmd.Stderr = io.Discard
	if cmd.Run() != nil {
		return nil, errors.New("credential_process failed (output suppressed)")
	}
	var doc struct {
		Schema string                     `json:"schemaVersion"`
		Fields map[string]json.RawMessage `json:"fields"`
	}
	d := json.NewDecoder(&b)
	if d.Decode(&doc) != nil || doc.Schema != "uis.credential-process/v1" {
		return nil, errors.New("invalid credential_process document")
	}
	var extra interface{}
	if d.Decode(&extra) != io.EOF {
		return nil, errors.New("credential_process must emit one document")
	}
	for _, f := range required {
		if out[f] != "" {
			continue
		}
		var value string
		if json.Unmarshal(doc.Fields[f], &value) != nil || value == "" {
			return nil, errors.New("credential field unavailable: " + f)
		}
		out[f] = value
	}
	for _, f := range optional {
		var value string
		if json.Unmarshal(doc.Fields[f], &value) == nil && value != "" {
			out[f] = value
		}
	}
	return out, nil
}
