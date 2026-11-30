package supervisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const RunDir = "/run/helium-agent"

var uuid = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
var account = regexp.MustCompile("^helium-[a-z0-9]{1,20}$")

type Profile struct {
	ID         string   `json:"id"`
	User       string   `json:"user"`
	Argv       []string `json:"argv"`
	MemoryMiB  int      `json:"memory_mib"`
	CPUPercent int      `json:"cpu_percent"`
	Tasks      int      `json:"tasks"`
}
type Server struct {
	Profile
	runtimeImage string
	runtime      *runtimeProfile
	resources    build
	ports        []netip.AddrPort
	activity     sync.RWMutex
	installMu    sync.Mutex
	vanilla      bool
	managed      bool
	suspended    bool
	uid          int
	gid          int
	mu           sync.Mutex
}
type Registry map[string]*Server

func Load(r io.Reader) (Registry, error) {
	var profiles []Profile
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&profiles); err != nil {
		return nil, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("unexpected trailing configuration")
	}
	registry := Registry{}
	used := map[int]bool{}
	for _, p := range profiles {
		if !uuid.MatchString(p.ID) || !account.MatchString(p.User) || len(p.Argv) == 0 || !filepath.IsAbs(p.Argv[0]) || p.MemoryMiB < 1 || p.MemoryMiB > 1048576 || p.CPUPercent < 1 || p.CPUPercent > 10000 || p.Tasks < 1 || p.Tasks > 65536 {
			return nil, fmt.Errorf("invalid profile %q", p.ID)
		}
		for _, arg := range p.Argv {
			if strings.ContainsRune(arg, 0) {
				return nil, errors.New("invalid argument")
			}
		}
		u, err := user.Lookup(p.User)
		if err != nil {
			return nil, err
		}
		uid, err := strconv.Atoi(u.Uid)
		if err != nil || uid <= 0 {
			return nil, errors.New("invalid workload uid")
		}
		gid, err := strconv.Atoi(u.Gid)
		if err != nil || gid <= 0 {
			return nil, errors.New("invalid workload gid")
		}
		if registry[p.ID] != nil || used[uid] {
			return nil, errors.New("duplicate server or workload identity")
		}
		registry[p.ID] = &Server{Profile: p, uid: uid, gid: gid}
		used[uid] = true
	}
	return registry, nil
}
