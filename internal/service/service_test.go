package service

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

var service = Service{
	Args: []string{"/opt/a b/borgy", "--home", `/x/100% "$HOME"\<&`, "daemon", "run"},
	Env:  []string{"PATH=/bin:/a b", "HOME=/root"},
	Log:  "/x/100%/log",
}

func TestSystemdUnit(t *testing.T) {
	got := systemdUnit(service, "default.target")
	for _, want := range []string{
		`ExecStart=:"/opt/a b/borgy" "--home" "/x/100%% \"$HOME\"\\<&" "daemon" "run"` + "\n",
		`Environment="PATH=/bin:/a b"` + "\n",
		"StandardOutput=append:/x/100%%/log\nStandardError=append:/x/100%%/log\n",
		"WantedBy=default.target\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in:\n%s", want, got)
		}
	}
}

func TestLaunchdPlist(t *testing.T) {
	got := launchdPlist(service)
	var texts []string
	d := xml.NewDecoder(strings.NewReader(got))
	for {
		token, err := d.Token()
		if err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("%v in:\n%s", err, got)
		}
		if c, ok := token.(xml.CharData); ok && strings.TrimSpace(string(c)) != "" {
			texts = append(texts, string(c))
		}
	}
	want := "Label|com.lachaloupe.borgy|ProgramArguments|" + strings.Join(service.Args, "|") +
		"|EnvironmentVariables|PATH|/bin:/a b|HOME|/root|StandardOutPath|/x/100%/log|StandardErrorPath|/x/100%/log|RunAtLoad|KeepAlive|SuccessfulExit|AbandonProcessGroup"
	if got := strings.Join(texts, "|"); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestSeveralLines(t *testing.T) {
	if err := write(Service{Args: []string{"a\nb"}}, ""); err == nil {
		t.Error("no error")
	}
}
