package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
)

const unit = "borgy.service"

var arguments = systemdArguments

func file() (string, error) {
	if os.Getuid() == 0 {
		return "/etc/systemd/system/" + unit, nil
	}
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "systemd/user", unit), err
}

func systemctl(args ...string) error {
	if os.Getuid() != 0 {
		args = append([]string{"--user"}, args...)
	}
	return run("systemctl", args...)
}

// Check says why the machine can't have a service, if so.
func Check() error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("only systemd can run borgy as a service on Linux, and this machine has none")
	}
	return systemctl("show", "--property=Version")
}

// Install installs the service, or changes it, and starts it.
// The warning, if any, is what else it needs.
func Install(s Service) (warning string, err error) {
	path, err := file()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	target := "default.target"
	if os.Getuid() == 0 {
		target = "multi-user.target"
	}
	if err := write(s, systemdUnit(s, target)); err != nil {
		return "", err
	}
	if err := errors.Join(systemctl("daemon-reload"), systemctl("enable", unit), systemctl("restart", unit)); err != nil {
		return "", err
	}
	if os.Getuid() == 0 {
		return "", nil
	}
	// Without it, a user's services only run while they are logged in.
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat("/var/lib/systemd/linger/" + u.Username); err == nil {
		return "", nil
	}
	if err := run("loginctl", "--no-ask-password", "enable-linger", u.Username); err != nil {
		return fmt.Sprintf("borgy and its jobs end when you log out, and start when you log in, until you run: sudo loginctl enable-linger %s", u.Username), nil
	}
	return "", nil
}

// Uninstall stops the service, and removes it.
func Uninstall() error {
	path, err := file()
	if err != nil {
		return err
	}
	if err := systemctl("disable", "--now", unit); err != nil {
		return err
	}
	return errors.Join(os.Remove(path), systemctl("daemon-reload"))
}

// Start starts the service, if it doesn't run.
func Start() error { return systemctl("start", unit) }
