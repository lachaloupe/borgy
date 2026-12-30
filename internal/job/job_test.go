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
		"GPUs":              {Spec{Image: "i", CPU: 1, GPU: 2}, true},
		"negative GPUs":     {Spec{Image: "i", CPU: 1, GPU: -1}, false},
		"volumes":           {Spec{Image: "i", CPU: 1, Volumes: []Volume{{Name: "a", At: "/a"}, {Dir: "/b", At: "/b", ReadOnly: true}}}, true},
		"command's volume":  {Spec{Command: command, CPU: 1, Volumes: []Volume{{Name: "a"}}}, true},
		"  two alike":       {Spec{Command: command, CPU: 1, Volumes: []Volume{{Name: "a-b"}, {Name: "a.b"}}}, false},
		"  its place":       {Spec{Command: command, CPU: 1, Volumes: []Volume{{Name: "a", At: "/a"}}}, false},
		"  a directory":     {Spec{Command: command, CPU: 1, Volumes: []Volume{{Dir: "/a"}}}, false},
		"volume, nowhere":   {Spec{Image: "i", CPU: 1, Volumes: []Volume{{Name: "a"}}}, false},
		"volume, two":       {Spec{Image: "i", CPU: 1, Volumes: []Volume{{Name: "a", Dir: "/a", At: "/a"}}}, false},
		"volume, none":      {Spec{Image: "i", CPU: 1, Volumes: []Volume{{At: "/a"}}}, false},
		"volume's name":     {Spec{Image: "i", CPU: 1, Volumes: []Volume{{Name: "../a", At: "/a"}}}, false},
		"volume's path":     {Spec{Image: "i", CPU: 1, Volumes: []Volume{{Dir: "a", At: "/a"}}}, false},
		"volume's lines":    {Spec{Image: "i", CPU: 1, Volumes: []Volume{{Dir: "/a\nb", At: "/a"}}}, false},
		"zero byte":         {Spec{Command: []string{"a\x00"}, CPU: 1}, false},
		"variable":          {Spec{Command: command, CPU: 1, Env: []string{"a=b=c\nd"}}, true},
		"no value":          {Spec{Command: command, CPU: 1, Env: []string{"a"}}, false},
		"no name":           {Spec{Command: command, CPU: 1, Env: []string{"=a"}}, false},
		"lines, image":      {Spec{Image: "i", CPU: 1, Env: []string{"a=b\nc=d"}}, false},
		"comment as a name": {Spec{Image: "i", CPU: 1, Env: []string{"#a=b"}}, false},
		"places":            {Spec{Command: command, CPU: 1, Machine: "pi-4.lan", Needs: []string{"tv", "arm64"}}, true},
		"machine's name":    {Spec{Command: command, CPU: 1, Machine: "A b"}, false},
		"capability's name": {Spec{Command: command, CPU: 1, Needs: []string{"-x"}}, false},
		"label":             {Spec{Command: command, CPU: 1, Labels: map[string]string{"a": "b=c d"}}, true},
		"label's name":      {Spec{Command: command, CPU: 1, Labels: map[string]string{"a,b": ""}}, false},
		"label's lines":     {Spec{Command: command, CPU: 1, Labels: map[string]string{"a": "b\nc"}}, false},
	} {
		if err := c.spec.Check(); (err == nil) != c.ok {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestHas(t *testing.T) {
	s := Spec{Labels: map[string]string{"agent": "it", "empty": ""}}
	for want, all := range map[bool][][]string{
		true:  {nil, {"agent"}, {"agent=it"}, {"empty="}, {"agent=it", "empty"}},
		false: {{"agent="}, {"agent=i"}, {"other"}, {"agent=it", "other="}},
	} {
		for _, labels := range all {
			if s.Has(labels) != want {
				t.Errorf("%q: want %v", labels, want)
			}
		}
	}
}

func TestNewID(t *testing.T) {
	if a, b := NewID(), NewID(); len(a) != 8 || a == b {
		t.Errorf("got %q and %q", a, b)
	}
}
