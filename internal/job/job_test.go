package job

import "testing"

func TestCheck(t *testing.T) {
	command := []string{"true"}
	for name, c := range map[string]struct {
		spec Spec
		ok   bool
	}{
		"command":           {Spec{Command: command, CPU: 1}, true},
		"image":             {Spec{Image: "i", CPU: 1}, true},
		"nothing":           {Spec{CPU: 1}, false},
		"empty command":     {Spec{Command: []string{""}, CPU: 1}, false},
		"flag as image":     {Spec{Image: "--privileged", CPU: 1}, false},
		"relative dir":      {Spec{Command: command, CPU: 1, Dir: "a"}, false},
		"no CPU":            {Spec{Command: command}, false},
		"negative memory":   {Spec{Command: command, CPU: 1, Mem: -1}, false},
		"zero byte":         {Spec{Command: []string{"a\x00"}, CPU: 1}, false},
		"variable":          {Spec{Command: command, CPU: 1, Env: []string{"a=b=c\nd"}}, true},
		"no value":          {Spec{Command: command, CPU: 1, Env: []string{"a"}}, false},
		"no name":           {Spec{Command: command, CPU: 1, Env: []string{"=a"}}, false},
		"lines, image":      {Spec{Image: "i", CPU: 1, Env: []string{"a=b\nc=d"}}, false},
		"comment as a name": {Spec{Image: "i", CPU: 1, Env: []string{"#a=b"}}, false},
	} {
		if err := c.spec.Check(); (err == nil) != c.ok {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestNewID(t *testing.T) {
	if a, b := NewID(), NewID(); len(a) != 8 || a == b {
		t.Errorf("got %q and %q", a, b)
	}
}
