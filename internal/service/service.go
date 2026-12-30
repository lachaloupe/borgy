// Package service has the machine start borgy's daemon, and start it again if it fails: with systemd, or launchd on macOS.
//
// It runs as whoever installs it, which is also who its jobs run as: for the root user, it is the machine's service, and the user's own for others.
package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
)

// Service is how to run the daemon.
type Service struct {
	// Args are the command and its arguments.
	Args []string
	// Env are variables, NAME=VALUE.
	Env []string
	// Log is the file that it writes to.
	Log string
}

// Installed returns whether there is a service, and whether it runs args.
func Installed(args []string) (installed, same bool, err error) {
	path, err := file()
	if err != nil {
		return false, false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	} else if err != nil {
		return false, false, err
	}
	// Whatever the executable's path, which an upgrade may change.
	return true, bytes.Contains(data, []byte(arguments(args[1:]))), nil
}

// write writes the service's file.
func write(s Service, content string) error {
	for _, v := range append(append([]string{s.Log}, s.Args...), s.Env...) {
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%q has several lines, which a service can't have", v)
		}
	}
	path, err := file()
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// run runs a command, and has what it says as its error.
func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if text := strings.TrimSpace(string(out)); err != nil && text != "" {
		return fmt.Errorf("%s: %s", name, text)
	} else if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// systemdUnit is the service for systemd.
// Only the daemon ends with the service: its jobs go on, and may use as many processes as they like, or too much memory.
func systemdUnit(s Service, target string) string {
	var env strings.Builder
	for _, v := range s.Env {
		fmt.Fprintf(&env, "Environment=%s\n", systemdArguments([]string{v}))
	}
	// The colon has systemd leave $ as it is.
	return fmt.Sprintf(`# Made by borgy daemon install.
[Unit]
Description=borgy, which runs jobs

[Service]
ExecStart=:%s %s
%sStandardOutput=append:%s
StandardError=append:%[4]s
Restart=on-failure
RestartSec=5
KillMode=process
OOMPolicy=continue
TasksMax=infinity

[Install]
WantedBy=%s
`, systemdArguments(s.Args[:1]), systemdArguments(s.Args[1:]), env.String(), strings.ReplaceAll(s.Log, "%", "%%"), target)
}

func systemdArguments(args []string) string {
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%")
	var quoted []string
	for _, arg := range args {
		quoted = append(quoted, `"`+quote.Replace(arg)+`"`)
	}
	return strings.Join(quoted, " ")
}

// launchdLabel is the service's name for launchd.
const launchdLabel = "com.lachaloupe.borgy"

// launchdPlist is the service for launchd.
// AbandonProcessGroup has jobs go on after the daemon.
func launchdPlist(s Service) string {
	var env strings.Builder
	for _, v := range s.Env {
		name, value, _ := strings.Cut(v, "=")
		fmt.Fprintf(&env, "\t\t<key>%s</key>\n\t\t<string>%s</string>\n", escape(name), escape(value))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Made by borgy daemon install. -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
%s%s	</array>
	<key>EnvironmentVariables</key>
	<dict>
%s	</dict>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%[5]s</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>AbandonProcessGroup</key>
	<true/>
</dict>
</plist>
`, launchdLabel, launchdArguments(s.Args[:1]), launchdArguments(s.Args[1:]), env.String(), escape(s.Log))
}

func launchdArguments(args []string) string {
	var b strings.Builder
	for _, arg := range args {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", escape(arg))
	}
	return b.String()
}

func escape(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}
