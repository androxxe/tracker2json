package command

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/androxxe/tracker2json/internal/gt06"
)

// Command names accepted by POST /api/v1/commands/{imei}.
const (
	SetInterval = "set_interval"
	Sleep       = "sleep"
	Wake        = "wake"
	LocateNow   = "locate_now"
	Reboot      = "reboot"
)

// ErrUnsupportedCommand is returned for a command outside the v1 contract.
var ErrUnsupportedCommand = errors.New("command: unsupported command")

// Spec maps contract commands to device ASCII commands.
//
// GT06 v1.8.1 only documents DWXX# (locate), DYD#/HFYD# (relay), and ADDRESS.
// The other defaults are placeholders for newer GT06N firmware and must be
// validated against the pilot device; every template can be overridden by
// environment variable so no code change is needed once the vendor list is
// known.
type Spec struct {
	SetInterval string
	Sleep       string
	Wake        string
	LocateNow   string
	Reboot      string
	Password    string
}

// DefaultSpec returns the best-effort defaults.
func DefaultSpec() Spec {
	return Spec{
		SetInterval: "D0,0,0000,{{interval}},0",
		Sleep:       "D2,0,0000,0",
		Wake:        "D3,0,0000,0",
		LocateNow:   "DWXX#",
		Reboot:      "RESET#",
		Password:    "000000",
	}
}

// Validate checks that every template can produce a safe ASCII command.
func (s Spec) Validate() error {
	for name, tmpl := range map[string]string{
		SetInterval: s.SetInterval,
		Sleep:       s.Sleep,
		Wake:        s.Wake,
		LocateNow:   s.LocateNow,
		Reboot:      s.Reboot,
	} {
		if strings.TrimSpace(tmpl) == "" {
			return fmt.Errorf("command: %s template is empty", name)
		}
	}
	if s.Password == "" || !isPrintableASCII(s.Password) {
		return errors.New("command: password must be printable ASCII")
	}
	if _, err := s.Build(SetInterval, 30); err != nil {
		return fmt.Errorf("command: set_interval template: %w", err)
	}
	for _, name := range []string{Sleep, Wake, LocateNow, Reboot} {
		if _, err := s.Build(name, 0); err != nil {
			return fmt.Errorf("command: %s template: %w", name, err)
		}
	}
	return nil
}

// Build renders a contract command into the device's ASCII command string.
func (s Spec) Build(name string, seconds int) (string, error) {
	var tmpl string
	switch name {
	case SetInterval:
		if seconds != 10 && seconds != 30 && seconds != 300 {
			return "", fmt.Errorf("command: set_interval seconds must be 10, 30, or 300")
		}
		tmpl = s.SetInterval
	case Sleep:
		tmpl = s.Sleep
	case Wake:
		tmpl = s.Wake
	case LocateNow:
		tmpl = s.LocateNow
	case Reboot:
		tmpl = s.Reboot
	default:
		return "", ErrUnsupportedCommand
	}

	replacer := strings.NewReplacer(
		"{{seconds}}", strconv.Itoa(seconds),
		"{{interval}}", intervalMMSS(seconds),
		"{{password}}", s.Password,
	)
	text := gt06.SanitizeCommand(replacer.Replace(tmpl))
	if text == "" {
		return "", errors.New("command: rendered command is empty")
	}
	if strings.Contains(text, "{{") || strings.Contains(text, "}}") {
		return "", errors.New("command: template has an unresolved placeholder")
	}
	if len(text) > 200 {
		return "", fmt.Errorf("command: rendered command too long: %d bytes", len(text))
	}
	return text, nil
}

func intervalMMSS(seconds int) string {
	if seconds < 0 {
		seconds = 0
	}
	return fmt.Sprintf("%02d.%02d", seconds/60, seconds%60)
}

func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7E {
			return false
		}
	}
	return true
}
