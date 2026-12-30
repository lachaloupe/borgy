package service

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

var arguments = launchdArguments

func file() (string, error) {
	if os.Getuid() == 0 {
		return "/Library/LaunchDaemons/" + launchdLabel + ".plist", nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Library/LaunchAgents", launchdLabel+".plist"), err
}

func domain() string {
	if os.Getuid() == 0 {
		return "system"
	}
	return fmt.Sprintf("gui/%d", os.Getuid())
}

// Check says why the machine can't have a service, if so.
func Check() error { return nil }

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
	// It fails if there is no service.
	run("launchctl", "bootout", domain()+"/"+launchdLabel)
	if err := write(s, launchdPlist(s)); err != nil {
		return "", err
	}
	// The one before may take a moment to end.
	for range 20 {
		if err = run("launchctl", "bootstrap", domain(), path); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err == nil && os.Getuid() != 0 {
		warning = "borgy starts when you log in: for it to start with the machine, install it with sudo, and it and its jobs run as root"
	}
	return warning, err
}

// Uninstall stops the service, and removes it.
func Uninstall() error {
	path, err := file()
	if err != nil {
		return err
	}
	// It fails if the service isn't loaded.
	run("launchctl", "bootout", domain()+"/"+launchdLabel)
	return os.Remove(path)
}

// Start starts the service, if it doesn't run.
func Start() error { return run("launchctl", "kickstart", domain()+"/"+launchdLabel) }
