package supervisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type runtimeProfile struct {
	Startup   string            `json:"startup"`
	Argv      []string          `json:"argv"`
	Variables map[string]string `json:"variables"`
	rules     map[string]*regexp.Regexp
}

var placeholder = regexp.MustCompile(`\{\{([A-Z][A-Z0-9_]*)\}\}`)

func loadRuntimes() (map[string]*runtimeProfile, error) {
	b, e := os.ReadFile("/etc/helium-agent/runtimes.json")
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var profiles map[string]*runtimeProfile
	if e = json.Unmarshal(b, &profiles); e != nil {
		return nil, e
	}
	for image, p := range profiles {
		if p == nil || image == "" || p.Startup == "" || len(p.Argv) == 0 || !filepath.IsAbs(p.Argv[0]) || strings.Contains(p.Argv[0], "{") {
			return nil, fmt.Errorf("invalid native runtime %q", image)
		}
		p.rules = map[string]*regexp.Regexp{}
		for k, v := range p.Variables {
			r, e := regexp.Compile("^(?:" + v + ")$")
			if e != nil {
				return nil, e
			}
			p.rules[k] = r
		}
		for _, arg := range p.Argv {
			for _, m := range placeholder.FindAllStringSubmatch(arg, -1) {
				if m[1] != "SERVER_PORT" && p.rules[m[1]] == nil {
					return nil, fmt.Errorf("missing validation for %s", m[1])
				}
			}
		}
	}
	return profiles, nil
}
func (p *runtimeProfile) resolve(vars map[string]any, port int) ([]string, error) {
	values := map[string]string{"SERVER_PORT": strconv.Itoa(port)}
	for k, rule := range p.rules {
		v, ok := vars[k].(string)
		if !ok || len(v) > 4096 || strings.ContainsRune(v, 0) || !rule.MatchString(v) {
			return nil, fmt.Errorf("invalid runtime variable %s", k)
		}
		values[k] = v
	}
	argv := make([]string, len(p.Argv))
	for i, a := range p.Argv {
		argv[i] = placeholder.ReplaceAllStringFunc(a, func(k string) string { return values[k[2:len(k)-2]] })
	}
	return argv, nil
}
